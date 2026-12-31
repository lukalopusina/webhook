// Package httpx holds the Echo setup shared by the HTTP services: error
// format, tracing, request metrics and logging, and strict JSON decoding.
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v5"
	"github.com/labstack/echo/v5/middleware"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
)

const (
	maxRequestBody = 1 << 20
	scope          = "github.com/lukalopusina/webhook-platform/platform/httpx"
)

var (
	tracer = otel.Tracer(scope)

	requestDuration = telemetry.Must(otel.Meter(scope).Float64Histogram("http.server.request.duration",
		metric.WithDescription("Duration of HTTP requests handled by the service."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(telemetry.DurationBuckets...)))
)

// Probes are polled every few seconds by Docker; tracing them would bury the
// interesting traces.
var untraced = map[string]bool{"/healthz": true, "/readyz": true}

// Error is a client-facing error rendered as {"error":{"code","message"}}.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string   { return e.Message }
func (e *Error) StatusCode() int { return e.Status }

func NewError(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// New returns an Echo instance with tracing, metrics, request logging,
// recovery, and the JSON error format.
func New(log *zap.Logger) *echo.Echo {
	e := echo.New()
	e.Logger = logging.Slog(log)
	e.HTTPErrorHandler = errorHandler(log)
	// observe is outermost so that recovered panics are recorded as 500s.
	e.Use(observe(log))
	e.Use(middleware.Recover())
	return e
}

func errorHandler(log *zap.Logger) echo.HTTPErrorHandler {
	return func(c *echo.Context, err error) {
		if resp, _ := echo.UnwrapResponse(c.Response()); resp != nil && resp.Committed {
			return
		}
		var apiErr *Error
		switch {
		case errors.As(err, &apiErr):
		case echo.StatusCode(err) != 0:
			status := echo.StatusCode(err)
			apiErr = NewError(status, "http_error", "%s", http.StatusText(status))
		default:
			logging.WithTrace(c.Request().Context(), log).Error("request failed",
				zap.String("method", c.Request().Method),
				zap.String("path", c.Request().URL.Path),
				zap.Error(err))
			apiErr = NewError(http.StatusInternalServerError, "internal", "internal error")
		}
		_ = c.JSON(apiErr.Status, map[string]*Error{"error": apiErr})
	}
}

// observe starts a server span (continuing the caller's trace when the request
// carries a traceparent header), records request duration by route template,
// and logs at debug level.
func observe(log *zap.Logger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c *echo.Context) error {
			req := c.Request()
			if untraced[req.URL.Path] {
				return next(c)
			}
			ctx := otel.GetTextMapPropagator().Extract(req.Context(), propagation.HeaderCarrier(req.Header))
			ctx, span := tracer.Start(ctx, req.Method, trace.WithSpanKind(trace.SpanKindServer),
				trace.WithAttributes(semconv.HTTPRequestMethodKey.String(req.Method), semconv.URLPath(req.URL.Path)))
			defer span.End()
			c.SetRequest(req.WithContext(ctx))

			start := time.Now()
			err := next(c)
			elapsed := time.Since(start)
			_, status := echo.ResolveResponseStatus(c.Response(), err)
			route := c.Path()
			if route == "" {
				route = "unmatched"
			}

			span.SetName(req.Method + " " + route)
			span.SetAttributes(semconv.HTTPRoute(route), semconv.HTTPResponseStatusCode(status))
			if status >= 500 {
				span.SetStatus(codes.Error, http.StatusText(status))
			}
			requestDuration.Record(ctx, elapsed.Seconds(), metric.WithAttributes(
				semconv.HTTPRequestMethodKey.String(req.Method),
				semconv.HTTPRoute(route),
				semconv.HTTPResponseStatusCode(status)))
			if ce := log.Check(zap.DebugLevel, "http request"); ce != nil {
				ce.Write(zap.String("method", req.Method), zap.String("path", req.URL.Path),
					zap.Int("status", status), zap.Duration("duration", elapsed))
			}
			return err
		}
	}
}

// DecodeJSON decodes a size-limited JSON body and rejects unknown fields.
func DecodeJSON(c *echo.Context, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(c.Response(), c.Request().Body, maxRequestBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return NewError(http.StatusBadRequest, "invalid_json", "invalid request body: %v", err)
	}
	return nil
}

// QueryInt parses an optional integer query parameter clamped to [lo, hi].
func QueryInt(c *echo.Context, key string, def, lo, hi int) int {
	n, err := strconv.Atoi(c.QueryParam(key))
	if err != nil {
		return def
	}
	return max(lo, min(n, hi))
}

// Serve runs srv until ctx is cancelled, then shuts down gracefully, waiting
// up to shutdownTimeout for in-flight requests.
func Serve(ctx context.Context, srv *http.Server, shutdownTimeout time.Duration, log *zap.Logger) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", zap.String("addr", srv.Addr))

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down; waiting for in-flight requests", zap.Duration("timeout", shutdownTimeout))
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Health registers GET /healthz.
func Health(e *echo.Echo) {
	e.GET("/healthz", func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) })
}
