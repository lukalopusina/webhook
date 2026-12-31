// Package relay moves events from the transactional outbox to NATS JetStream.
//
// Each round claims a batch of unpublished rows (FOR UPDATE SKIP LOCKED),
// publishes them, and marks the acknowledged ones as published in the same
// transaction. A crash between the broker acknowledgment and the commit
// publishes those events again after a restart: delivery to the broker is
// at least once. JetStream drops the copies within its duplicate window
// (Nats-Msg-Id = event ID); later copies reach the dispatcher (stage 4 adds
// the inbox for that).
package relay

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/outbox"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
)

const (
	scope      = "github.com/lukalopusina/webhook-platform/services/outbox-relay/internal/relay"
	purgeEvery = time.Minute
	purgeBatch = 1000
	errorPause = time.Second
)

var (
	tracer = otel.Tracer(scope)
	meter  = otel.Meter(scope)

	published = telemetry.Must(meter.Int64Counter("webhook.outbox.published",
		metric.WithDescription("Outbox events published to the broker by the relay.")))

	publishErrors = telemetry.Must(meter.Int64Counter("webhook.outbox.publish.errors",
		metric.WithDescription("Outbox events the relay failed to publish; they stay in the outbox and are retried.")))

	duplicates = telemetry.Must(meter.Int64Counter("webhook.outbox.duplicates",
		metric.WithDescription("Republished events the broker recognised by message ID and discarded.")))

	publishDelay = telemetry.Must(meter.Float64Histogram("webhook.outbox.publish.delay",
		metric.WithDescription("Time from the outbox insert (database clock, just before the business commit) "+
			"to the commit of the relay's mark after the broker acknowledgment (relay clock)."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(telemetry.LagBuckets...)))

	batchSize = telemetry.Must(meter.Int64Histogram("webhook.outbox.batch.size",
		metric.WithDescription("Rows claimed per relay round (rounds that found work)."),
		metric.WithExplicitBucketBoundaries(1, 2, 5, 10, 20, 50, 100, 200, 500, 1000)))

	purged = telemetry.Must(meter.Int64Counter("webhook.outbox.purged",
		metric.WithDescription("Published outbox rows deleted after OUTBOX_RETENTION.")))

	pendingGauge = telemetry.Must(meter.Int64ObservableGauge("webhook.outbox.pending",
		metric.WithDescription("Outbox rows not yet published.")))

	oldestGauge = telemetry.Must(meter.Float64ObservableGauge("webhook.outbox.oldest.age",
		metric.WithDescription("Age of the oldest unpublished outbox row."),
		metric.WithUnit("s")))
)

type Relay struct {
	DB             *sqlx.DB
	JetStream      jetstream.JetStream
	Mode           string
	BatchSize      int
	PollInterval   time.Duration
	PublishTimeout time.Duration
	Retention      time.Duration
	// Wake signals new outbox rows (LISTEN/NOTIFY); nil means polling only.
	Wake <-chan struct{}
	Log  *zap.Logger
}

// Run relays until ctx is cancelled. A full batch is followed immediately by
// the next one; otherwise the relay sleeps for PollInterval or until woken.
func (r *Relay) Run(ctx context.Context) error {
	reg, err := meter.RegisterCallback(r.observeBacklog, pendingGauge, oldestGauge)
	if err != nil {
		return err
	}
	defer func() { _ = reg.Unregister() }()
	go r.purgeLoop(ctx)

	for {
		n, err := r.relayBatch(ctx)
		wait := r.PollInterval
		switch {
		case err != nil:
			r.Log.Warn("relay batch", zap.Error(err))
			wait = max(wait, errorPause)
		case n == r.BatchSize:
			wait = 0
		}
		if wait == 0 {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		case <-r.Wake:
		}
	}
}

// relayBatch returns the number of rows claimed. A started batch is finished
// even during shutdown, so stopping the relay does not cause duplicates.
func (r *Relay) relayBatch(ctx context.Context) (int, error) {
	ctx = context.WithoutCancel(ctx)
	tx, err := r.DB.BeginTxx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	recs, err := outbox.Claim(ctx, tx, r.BatchSize)
	if err != nil || len(recs) == 0 {
		return 0, err
	}
	modeAttr := metric.WithAttributes(attribute.String("mode", r.Mode))
	batchSize.Record(ctx, int64(len(recs)), modeAttr)

	acked, dups := r.publish(ctx, recs)
	fault.Crash(fault.AfterPublishBeforeMark)
	if len(acked) > 0 {
		if err := outbox.MarkPublished(ctx, tx, acked); err != nil {
			return len(recs), fmt.Errorf("mark published: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return len(recs), fmt.Errorf("commit: %w", err)
	}

	now := time.Now()
	for _, rec := range recs {
		if slices.Contains(acked, rec.Seq) {
			publishDelay.Record(ctx, now.Sub(rec.CreatedAt).Seconds(), modeAttr)
		}
	}
	published.Add(ctx, int64(len(acked)), modeAttr)
	if dups > 0 {
		duplicates.Add(ctx, int64(dups), modeAttr)
		r.Log.Info("broker discarded republished events", zap.Int("duplicates", dups))
	}
	if failed := len(recs) - len(acked); failed > 0 {
		publishErrors.Add(ctx, int64(failed), modeAttr)
		return len(recs), fmt.Errorf("%d of %d events not acknowledged by the broker", failed, len(recs))
	}
	return len(recs), nil
}

// publish sends the batch asynchronously and returns the sequence numbers of
// the rows the broker acknowledged, and how many of those it had already seen.
// Each message continues the trace of the API request that wrote it.
func (r *Relay) publish(ctx context.Context, recs []outbox.Record) ([]int64, int) {
	ctx, cancel := context.WithTimeout(ctx, r.PublishTimeout)
	defer cancel()

	futures := make([]jetstream.PubAckFuture, len(recs))
	spans := make([]trace.Span, len(recs))
	for i, rec := range recs {
		_, span := tracer.Start(rec.Context(ctx), "publish "+broker.Stream, trace.WithSpanKind(trace.SpanKindProducer),
			trace.WithAttributes(
				semconv.MessagingSystemNameKey.String("nats"),
				semconv.MessagingDestinationName(rec.Subject),
				semconv.MessagingMessageID(rec.EventID),
				attribute.Int64("webhook.outbox.seq", rec.Seq)))
		spans[i] = span
		msg := &nats.Msg{Subject: rec.Subject, Data: rec.Payload}
		broker.InjectTrace(trace.ContextWithSpan(ctx, span), msg)
		f, err := r.JetStream.PublishMsgAsync(msg, jetstream.WithMsgID(rec.EventID))
		if err != nil {
			endSpan(span, err)
			spans[i] = nil
			continue
		}
		futures[i] = f
	}

	var acked []int64
	dups := 0
	for i, f := range futures {
		if f == nil {
			continue
		}
		select {
		case ack := <-f.Ok():
			acked = append(acked, recs[i].Seq)
			if ack.Duplicate {
				dups++
				spans[i].SetAttributes(attribute.Bool("messaging.nats.duplicate", true))
			}
			endSpan(spans[i], nil)
		case err := <-f.Err():
			endSpan(spans[i], err)
		case <-ctx.Done():
			endSpan(spans[i], ctx.Err())
		}
	}
	return acked, dups
}

func endSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "publish failed")
	}
	span.End()
}

func (r *Relay) purgeLoop(ctx context.Context) {
	t := time.NewTicker(purgeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n, err := outbox.Purge(ctx, r.DB, r.Retention, purgeBatch)
		if n > 0 {
			purged.Add(ctx, n, metric.WithAttributes(attribute.String("mode", r.Mode)))
			r.Log.Info("purged published outbox rows", zap.Int64("rows", n), zap.Duration("retention", r.Retention))
		}
		if err != nil && ctx.Err() == nil {
			r.Log.Warn("purge outbox", zap.Error(err))
		}
	}
}

func (r *Relay) observeBacklog(ctx context.Context, o metric.Observer) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	pending, oldest, err := outbox.Backlog(ctx, r.DB)
	if err != nil {
		return nil
	}
	attrs := metric.WithAttributes(attribute.String("mode", r.Mode))
	o.ObserveInt64(pendingGauge, pending, attrs)
	o.ObserveFloat64(oldestGauge, oldest.Seconds(), attrs)
	return nil
}
