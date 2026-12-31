package webhook

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/lukalopusina/webhook-platform/platform/retry"
)

const (
	storedResponseBytes = 1024
	drainResponseBytes  = 64 << 10
)

// Attempt is the outcome of one HTTP request to an endpoint.
type Attempt struct {
	Number       int       `db:"attempt_number" json:"attempt_number"`
	StartedAt    time.Time `db:"started_at" json:"started_at"`
	DurationMS   float64   `db:"duration_ms" json:"duration_ms"`
	StatusCode   int       `db:"status_code" json:"status_code,omitempty"`
	Error        string    `db:"error" json:"error,omitempty"`
	ResponseBody string    `db:"response_body" json:"response_body,omitempty"`
	// RetryAfter is the receiver's Retry-After header; it is not stored.
	RetryAfter time.Duration `db:"-" json:"-"`
}

func (a Attempt) Succeeded() bool {
	return a.Error == "" && a.StatusCode >= 200 && a.StatusCode < 300
}

// Outcome classifies the attempt for metrics: success, http_error, timeout, or network_error.
func (a Attempt) Outcome() string {
	switch {
	case a.Succeeded():
		return "success"
	case a.StatusCode != 0:
		return "http_error"
	case a.Error == errTimeout:
		return "timeout"
	default:
		return "network_error"
	}
}

const errTimeout = "timeout"

type Sender struct {
	client *http.Client
}

// NewSender returns a sender with a per-attempt timeout. Redirects are not
// followed, so a merchant URL cannot bounce requests to another host, and
// every connection goes through the guard, directly rather than through a
// proxy from the environment, so it reaches only public addresses.
// Each attempt is a client span; the traceparent header is only sent to
// merchants when propagateTrace is set, since it reveals internal trace IDs.
func NewSender(timeout time.Duration, propagateTrace bool, guard *Guard) *Sender {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = guard.DialContext(&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second})
	transport.MaxIdleConns = 512
	transport.MaxIdleConnsPerHost = 128
	propagator := propagation.NewCompositeTextMapPropagator()
	if propagateTrace {
		propagator = otel.GetTextMapPropagator()
	}
	return &Sender{client: &http.Client{
		Timeout: timeout,
		Transport: otelhttp.NewTransport(transport,
			otelhttp.WithPropagators(propagator),
			otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string { return r.Method + " webhook" })),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// Send signs body with the endpoint secret and POSTs it. msgID must stay
// stable across retries of the same delivery so receivers can deduplicate.
func (s *Sender) Send(ctx context.Context, ep Endpoint, msgID string, body []byte, number int) Attempt {
	start := time.Now()
	a := Attempt{Number: number, StartedAt: start.UTC()}
	s.send(ctx, ep, msgID, body, start, &a)
	a.DurationMS = float64(time.Since(start).Microseconds()) / 1000
	return a
}

func (s *Sender) send(ctx context.Context, ep Endpoint, msgID string, body []byte, start time.Time, a *Attempt) {
	sig, err := Sign(ep.Secret, msgID, start, body)
	if err != nil {
		a.Error = "sign: " + err.Error()
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, bytes.NewReader(body))
	if err != nil {
		a.Error = "build request: " + err.Error()
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "webhook-platform/0.1")
	req.Header.Set(HeaderID, msgID)
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(start.Unix(), 10))
	req.Header.Set(HeaderSignature, sig)
	req.Header.Set(HeaderAttempt, strconv.Itoa(a.Number))

	resp, err := s.client.Do(req)
	if err != nil {
		if isTimeout(err) {
			a.Error = errTimeout
		} else {
			a.Error = err.Error()
		}
		return
	}
	defer resp.Body.Close()
	a.StatusCode = resp.StatusCode
	a.RetryAfter = retry.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, storedResponseBytes))
	a.ResponseBody = string(snippet)
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, drainResponseBytes))
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var te interface{ Timeout() bool }
	return errors.As(err, &te) && te.Timeout()
}
