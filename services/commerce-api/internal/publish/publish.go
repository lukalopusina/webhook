// Package publish hands committed business events to the webhook pipeline.
// There is one Publisher per pipeline mode; the API does not know which
// stage it runs in beyond calling Publish.
package publish

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/delivery"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/mode"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
)

// Result.Status values.
const (
	StatusDelivered = "delivered" // webhooks were attempted inside the request
	StatusQueued    = "queued"    // event was handed to the broker
	StatusStored    = "stored"    // event committed to the outbox with the change
	StatusFailed    = "failed"    // event did not reach the pipeline
)

// Result describes what happened to an event inside the API request. In
// asynchronous modes it only says the event was handed off.
type Result struct {
	Mode           string             `json:"mode"`
	EventID        string             `json:"event_id"`
	Status         string             `json:"status"`
	DurationMS     float64            `json:"duration_ms"`
	StreamSequence uint64             `json:"stream_sequence,omitempty"`
	Deliveries     []delivery.Outcome `json:"deliveries"`
	Error          string             `json:"error,omitempty"`
}

// Publisher is called by the API after the business change has committed.
type Publisher interface {
	Publish(ctx context.Context, e event.Event) (Result, error)
}

type Deps struct {
	Webhooks       *webhook.Store
	Sender         *webhook.Sender
	JetStream      jetstream.JetStream
	PublishTimeout time.Duration
	OutboxNotify   bool // wake the relay with NOTIFY on commit
	Log            *zap.Logger
}

func New(m string, deps Deps) (Publisher, error) {
	switch m {
	case mode.Sync:
		return &Sync{deliverer: delivery.New(mode.Sync, deps.Webhooks, deps.Sender, deps.Log)}, nil
	case mode.AsyncDirect:
		if deps.JetStream == nil {
			return nil, errors.New("PIPELINE_MODE async-direct needs a NATS connection")
		}
		return &AsyncDirect{js: deps.JetStream, timeout: deps.PublishTimeout}, nil
	case mode.Outbox, mode.OutboxInbox, mode.DurableJobs:
		return &Outbox{mode: m, notify: deps.OutboxNotify}, nil
	default:
		return nil, fmt.Errorf("unknown PIPELINE_MODE %q (valid: %v)", m, mode.All)
	}
}

const scope = "github.com/lukalopusina/webhook-platform/services/commerce-api/internal/publish"

var (
	tracer = otel.Tracer(scope)
	meter  = otel.Meter(scope)

	publishDuration = telemetry.Must(meter.Float64Histogram("webhook.publish.duration",
		metric.WithDescription("Time the API request spends handing an event to the pipeline."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(telemetry.DurationBuckets...)))

	eventsPublished = telemetry.Must(meter.Int64Counter("webhook.events.published",
		metric.WithDescription("Business events handed to the pipeline by the API.")))

	publishErrors = telemetry.Must(meter.Int64Counter("webhook.publish.errors",
		metric.WithDescription("Events the API failed to hand to the pipeline after the business change committed.")))
)

// begin counts the event and returns a function that records the duration
// and any error, and returns the elapsed milliseconds for the Result.
func begin(ctx context.Context, m string, e event.Event) func(err error) float64 {
	start := time.Now()
	attrs := metric.WithAttributes(attribute.String("mode", m))
	eventsPublished.Add(ctx, 1, metric.WithAttributes(attribute.String("mode", m), attribute.String("type", e.Type)))
	return func(err error) float64 {
		elapsed := time.Since(start)
		publishDuration.Record(ctx, elapsed.Seconds(), attrs)
		if err != nil {
			publishErrors.Add(ctx, 1, attrs)
		}
		return float64(elapsed.Microseconds()) / 1000
	}
}
