package simulator

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/labstack/echo/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
)

const (
	maxWebhookBody     = 1 << 20
	signatureTolerance = 5 * time.Minute
	maxHang            = 5 * time.Minute
	// Not a registered status; used (as nginx does) when the client went away.
	statusClientClosed = 499
)

var receivedTotal = telemetry.Must(otel.Meter("github.com/lukalopusina/webhook-platform/services/merchant-simulator/internal/simulator").
	Int64Counter("simulator.webhooks.received",
		metric.WithDescription("Webhook requests received, by receiver profile and response status.")))

type Handler struct {
	Sim *Simulator
	Log *zap.Logger
}

func (h *Handler) Routes() *echo.Echo {
	e := httpx.New(h.Log)
	httpx.Health(e)

	e.POST("/hooks/:receiver", h.receive)

	ctl := e.Group("/control")
	ctl.GET("/presets", func(c *echo.Context) error {
		return c.JSON(http.StatusOK, map[string]any{"data": Presets})
	})
	ctl.GET("/receivers", func(c *echo.Context) error {
		return c.JSON(http.StatusOK, map[string]any{"data": h.Sim.List()})
	})
	ctl.GET("/receivers/:receiver", h.view)
	ctl.PUT("/receivers/:receiver", h.configure)
	ctl.DELETE("/receivers/:receiver", func(c *echo.Context) error {
		if err := h.Sim.Delete(c.Param("receiver")); err != nil {
			h.Log.Error("save simulator state", zap.Error(err))
		}
		return c.NoContent(http.StatusNoContent)
	})
	ctl.POST("/reset", func(c *echo.Context) error {
		if err := h.Sim.Reset(); err != nil {
			h.Log.Error("truncate receipt log", zap.Error(err))
		}
		return c.NoContent(http.StatusNoContent)
	})
	ctl.GET("/receipts", h.receipts)
	return e
}

// receipts streams the receipt log as JSON Lines, optionally only receipts
// at or after ?since=<RFC 3339 time>.
func (h *Handler) receipts(c *echo.Context) error {
	var since time.Time
	if v := c.QueryParam("since"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return httpx.NewError(http.StatusBadRequest, "invalid_since", "since must be an RFC 3339 time")
		}
		since = t
	}
	c.Response().Header().Set(echo.HeaderContentType, "application/x-ndjson")
	err := h.Sim.WriteReceipts(c.Response(), since)
	if errors.Is(err, ErrNoReceipts) {
		return httpx.NewError(http.StatusNotFound, "receipts_disabled", "set SIMULATOR_RECEIPTS_FILE to keep a receipt log")
	}
	return err
}

func (h *Handler) receive(c *echo.Context) error {
	name := c.Param("receiver")
	r := c.Request()
	body, err := io.ReadAll(http.MaxBytesReader(c.Response(), r.Body, maxWebhookBody))
	if err != nil {
		return httpx.NewError(http.StatusRequestEntityTooLarge, "body_too_large", "%v", err)
	}
	now := time.Now()
	cfg, admitted := h.Sim.Admit(name, now)
	eventID, eventType := eventSummary(body)
	rec := Received{
		WebhookID:  r.Header.Get(webhook.HeaderID),
		EventID:    eventID,
		Attempt:    attemptNumber(r.Header.Get(webhook.HeaderAttempt)),
		EventType:  eventType,
		ReceivedAt: now.UTC(),
	}
	if cfg.Secret != "" {
		valid := webhook.Verify(cfg.Secret, r.Header, body, signatureTolerance, now) == nil
		rec.SignatureValid = &valid
	}

	status := http.StatusTooManyRequests
	if admitted {
		var latency time.Duration
		if cfg.Hang {
			latency, status = maxHang, http.StatusGatewayTimeout
		} else {
			latency, status = Decide(cfg)
		}
		select {
		case <-time.After(latency):
		case <-r.Context().Done():
			status = statusClientClosed
		}
		rec.LatencyMS = int(time.Since(now).Milliseconds())
		if status == http.StatusOK && rec.SignatureValid != nil && !*rec.SignatureValid {
			status = http.StatusUnauthorized
		}
	}
	rec.Status = status
	rec = h.Sim.Record(name, rec)
	receivedTotal.Add(c.Request().Context(), 1, metric.WithAttributes(
		attribute.String("profile", cfg.Profile),
		attribute.String("status", strconv.Itoa(status)),
		attribute.Bool("duplicate", rec.Duplicate)))

	if status == http.StatusTooManyRequests && cfg.RetryAfterSeconds > 0 {
		c.Response().Header().Set("Retry-After", strconv.Itoa(cfg.RetryAfterSeconds))
	}
	return c.JSON(status, map[string]any{"received": status >= 200 && status < 300, "duplicate": rec.Duplicate})
}

func attemptNumber(v string) int {
	n, _ := strconv.Atoi(v)
	return n
}

func (h *Handler) view(c *echo.Context) error {
	v, ok := h.Sim.View(c.Param("receiver"), httpx.QueryInt(c, "limit", 50, 0, 10_000))
	if !ok {
		return httpx.NewError(http.StatusNotFound, "receiver_not_found", "receiver not found")
	}
	return c.JSON(http.StatusOK, v)
}

func (h *Handler) configure(c *echo.Context) error {
	var p ConfigPatch
	if err := httpx.DecodeJSON(c, &p); err != nil {
		return err
	}
	v, err := h.Sim.Configure(c.Param("receiver"), p)
	if errors.Is(err, ErrInvalidConfig) {
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_config", "%v", err)
	}
	if err != nil {
		h.Log.Error("save simulator state", zap.Error(err))
	}
	return c.JSON(http.StatusOK, v)
}
