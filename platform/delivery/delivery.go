// Package delivery records events with their deliveries and sends the
// webhooks. Stage 1 runs it inside the API request, later stages inside the
// dispatcher, so every stage delivers with exactly the same code.
package delivery

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
)

const scope = "github.com/lukalopusina/webhook-platform/platform/delivery"

var (
	tracer = otel.Tracer(scope)
	meter  = otel.Meter(scope)

	eventsProcessed = telemetry.Must(meter.Int64Counter("webhook.events.processed",
		metric.WithDescription("Events for which deliveries were recorded and attempted.")))

	attemptsTotal = telemetry.Must(meter.Int64Counter("webhook.delivery.attempts",
		metric.WithDescription("HTTP delivery attempts by outcome (success, http_error, timeout, network_error).")))

	attemptDuration = telemetry.Must(meter.Float64Histogram("webhook.delivery.attempt.duration",
		metric.WithDescription("Duration of individual HTTP delivery attempts."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(telemetry.DurationBuckets...)))

	inboxMessages = telemetry.Must(meter.Int64Counter("webhook.inbox.messages",
		metric.WithDescription("Messages checked against the transactional inbox, by result (new, duplicate).")))

	deliveryLag = telemetry.Must(meter.Float64Histogram("webhook.event.delivery.lag",
		metric.WithDescription("Time from the business event to the end of a delivery attempt (end-to-end latency)."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(telemetry.LagBuckets...)))
)

// ObserveAttempt records the metrics of one HTTP attempt and returns its
// outcome label. Delivery workers use it too, so all stages share the series.
func ObserveAttempt(ctx context.Context, mode string, occurredAt time.Time, a webhook.Attempt) string {
	outcome := a.Outcome()
	attrs := metric.WithAttributes(attribute.String("mode", mode), attribute.String("outcome", outcome))
	attemptsTotal.Add(ctx, 1, attrs)
	attemptDuration.Record(ctx, a.DurationMS/1000, attrs)
	deliveryLag.Record(ctx, time.Since(occurredAt).Seconds(), attrs)
	return outcome
}

// Outcome is the result of one delivery attempt as reported to callers.
type Outcome struct {
	DeliveryID string  `json:"delivery_id"`
	EndpointID string  `json:"endpoint_id"`
	Status     string  `json:"status"`
	StatusCode int     `json:"status_code,omitempty"`
	Error      string  `json:"error,omitempty"`
	DurationMS float64 `json:"duration_ms"`
}

// Deliverer sends each delivery of an event once, in parallel, without retries.
type Deliverer struct {
	mode     string
	inbox    string
	jobs     bool
	webhooks *webhook.Store
	sender   *webhook.Sender
	log      *zap.Logger
}

// New returns a Deliverer whose metrics carry the given pipeline mode label.
func New(mode string, webhooks *webhook.Store, sender *webhook.Sender, log *zap.Logger) *Deliverer {
	return &Deliverer{mode: mode, webhooks: webhooks, sender: sender, log: log}
}

// WithInbox makes Deliver deduplicate events through the transactional inbox
// of consumer.
func (d *Deliverer) WithInbox(consumer string) *Deliverer {
	d.inbox = consumer
	return d
}

// WithJobs makes Deliver only record the deliveries as durable jobs; delivery
// workers send them (stage 5). It requires the inbox.
func (d *Deliverer) WithJobs() *Deliverer {
	d.jobs = true
	return d
}

// Deliver returns an error only if the event or its deliveries could not be
// recorded; failed HTTP attempts are outcomes, not errors. body is sent as
// the webhook payload unchanged.
//
// Without the inbox, processing the same event again reuses its delivery rows
// and sends them again as the next attempt, so receivers see the same
// webhook-id twice. With the inbox, a repeated event only sends the
// deliveries that are still pending.
func (d *Deliverer) Deliver(ctx context.Context, e event.Event, body []byte) (_ []Outcome, err error) {
	name := "deliver "
	if d.jobs {
		name = "schedule "
	}
	ctx, span := tracer.Start(ctx, name+e.Type, trace.WithAttributes(
		attribute.String("webhook.event.id", e.ID),
		attribute.String("webhook.event.type", e.Type),
		attribute.String("webhook.merchant.id", e.MerchantID)))
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "record deliveries")
		}
		span.End()
	}()

	endpoints, err := d.webhooks.MatchEndpoints(ctx, e.MerchantID, e.Type)
	if err != nil {
		return nil, err
	}
	var deliveries []webhook.Delivery
	duplicate := false
	if d.inbox == "" {
		deliveries, err = d.webhooks.RecordEventAndDeliveries(ctx, e, body, endpoints)
	} else {
		deliveries, duplicate, err = d.webhooks.RecordEventOnce(ctx, d.inbox, e, body, endpoints, d.jobs)
	}
	if err != nil {
		return nil, err
	}
	modeAttr := attribute.String("mode", d.mode)
	span.SetAttributes(attribute.Int("webhook.deliveries", len(deliveries)))
	if d.inbox != "" {
		result := "new"
		if duplicate {
			result = "duplicate"
		}
		span.SetAttributes(attribute.Bool("webhook.inbox.duplicate", duplicate))
		inboxMessages.Add(ctx, 1, metric.WithAttributes(modeAttr, attribute.String("result", result)))
	}
	switch {
	case duplicate && d.jobs:
		logging.WithTrace(ctx, d.log).Info("duplicate event ignored, its jobs already exist",
			zap.String("event_id", e.ID), zap.String("event_type", e.Type))
	case duplicate:
		logging.WithTrace(ctx, d.log).Info("duplicate event, resuming pending deliveries only",
			zap.String("event_id", e.ID), zap.String("event_type", e.Type), zap.Int("pending", len(deliveries)))
	default:
		eventsProcessed.Add(ctx, 1, metric.WithAttributes(modeAttr, attribute.String("type", e.Type)))
	}
	if d.jobs {
		return []Outcome{}, nil
	}
	fault.Crash(fault.AfterRecordBeforeSend)

	byID := make(map[string]webhook.Endpoint, len(endpoints))
	for _, ep := range endpoints {
		byID[ep.ID] = ep
	}
	out := make([]Outcome, len(deliveries))
	var wg sync.WaitGroup
	for i, dl := range deliveries {
		ep, ok := byID[dl.EndpointID]
		if !ok {
			// Disabled or unsubscribed since the delivery was created.
			out[i] = Outcome{DeliveryID: dl.ID, EndpointID: dl.EndpointID, Status: dl.Status, Error: "endpoint no longer subscribed"}
			continue
		}
		wg.Go(func() {
			out[i] = d.deliverOne(ctx, e, dl, ep, body)
		})
	}
	wg.Wait()
	return out, nil
}

func (d *Deliverer) deliverOne(ctx context.Context, e event.Event, dl webhook.Delivery, ep webhook.Endpoint, body []byte) Outcome {
	a := d.sender.Send(ctx, ep, dl.ID, body, dl.AttemptCount+1)
	outcome := ObserveAttempt(ctx, d.mode, e.OccurredAt, a)

	status := webhook.StatusFailed
	if a.Succeeded() {
		status = webhook.StatusSucceeded
	}
	log := logging.WithTrace(ctx, d.log)
	if err := d.webhooks.RecordAttempt(ctx, dl.ID, a, status); err != nil {
		log.Error("record delivery attempt", zap.String("delivery_id", dl.ID), zap.Error(err))
	}
	fields := []zap.Field{
		zap.String("mode", d.mode), zap.String("delivery_id", dl.ID), zap.String("event_id", dl.EventID),
		zap.String("event_type", dl.EventType), zap.String("merchant_id", dl.MerchantID),
		zap.String("endpoint_id", ep.ID), zap.String("status", status), zap.Int("attempt", a.Number),
		zap.Int("status_code", a.StatusCode), zap.Float64("duration_ms", a.DurationMS), zap.String("outcome", outcome),
	}
	if status == webhook.StatusFailed {
		log.Warn("webhook delivery failed", append(fields, zap.String("error", a.Error))...)
	} else {
		log.Debug("webhook delivered", fields...)
	}

	return Outcome{
		DeliveryID: dl.ID,
		EndpointID: ep.ID,
		Status:     status,
		StatusCode: a.StatusCode,
		Error:      a.Error,
		DurationMS: a.DurationMS,
	}
}
