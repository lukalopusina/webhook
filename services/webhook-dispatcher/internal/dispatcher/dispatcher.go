// Package dispatcher consumes business events from JetStream and delivers
// their webhooks. Several replicas can share the durable consumer; JetStream
// hands each message to one of them.
package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/delivery"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
)

// nakDelay spaces out reprocessing when the database is unavailable.
const nakDelay = 5 * time.Second

const scope = "github.com/lukalopusina/webhook-platform/services/webhook-dispatcher/internal/dispatcher"

var (
	tracer = otel.Tracer(scope)
	meter  = otel.Meter(scope)

	messagesTotal = telemetry.Must(meter.Int64Counter("webhook.dispatcher.messages",
		metric.WithDescription("Broker messages handled by the dispatcher, by result (ack, nak, term).")))

	redeliveries = telemetry.Must(meter.Int64Counter("webhook.dispatcher.redeliveries",
		metric.WithDescription("Broker messages received more than once (crash before ack, ack timeout, nak).")))

	inFlight = telemetry.Must(meter.Int64UpDownCounter("webhook.dispatcher.in_flight",
		metric.WithDescription("Events currently being delivered by this replica.")))

	backlog = telemetry.Must(meter.Int64ObservableGauge("webhook.broker.consumer.messages",
		metric.WithDescription("Consumer backlog: pending = not yet delivered to a dispatcher, ack_pending = delivered but not acknowledged.")))

	inboxPurged = telemetry.Must(meter.Int64Counter("webhook.inbox.purged",
		metric.WithDescription("Inbox rows deleted after INBOX_RETENTION.")))

	inboxRows = telemetry.Must(meter.Int64ObservableGauge("webhook.inbox.rows",
		metric.WithDescription("Inbox rows (PostgreSQL planner estimate).")))

	inboxSize = telemetry.Must(meter.Int64ObservableGauge("webhook.inbox.size",
		metric.WithDescription("On-disk size of the inbox table including indexes."),
		metric.WithUnit("By")))
)

const (
	purgeEvery = time.Minute
	purgeBatch = 1000
)

type Dispatcher struct {
	Consumer    jetstream.Consumer
	Deliverer   *delivery.Deliverer
	Concurrency int
	Log         *zap.Logger

	// Inbox is set in inbox modes; its rows are purged after InboxRetention.
	Inbox          *webhook.Store
	InboxRetention time.Duration
	Mode           string
}

// Run processes messages until ctx is cancelled, then waits for events in
// progress to finish so their deliveries are recorded and acknowledged.
func (d *Dispatcher) Run(ctx context.Context) error {
	reg, err := meter.RegisterCallback(d.observeBacklog, backlog)
	if err != nil {
		return err
	}
	defer func() { _ = reg.Unregister() }()
	if d.Inbox != nil {
		reg, err := meter.RegisterCallback(d.observeInbox, inboxRows, inboxSize)
		if err != nil {
			return err
		}
		defer func() { _ = reg.Unregister() }()
		go d.purgeInbox(ctx)
	}

	it, err := d.Consumer.Messages(jetstream.PullMaxMessages(d.Concurrency))
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		it.Stop()
	}()

	msgs := make(chan jetstream.Msg)
	var wg sync.WaitGroup
	for range d.Concurrency {
		wg.Go(func() {
			for msg := range msgs {
				d.handle(msg)
			}
		})
	}
	defer func() {
		close(msgs)
		wg.Wait()
	}()

	for {
		msg, err := it.Next()
		if errors.Is(err, jetstream.ErrMsgIteratorClosed) {
			return nil
		}
		if err != nil {
			// Missed heartbeats and similar errors are transient; the
			// iterator keeps pulling after reconnecting.
			d.Log.Warn("consume", zap.Error(err))
			continue
		}
		msgs <- msg
	}
}

// handle processes one message inside a consumer span that continues the
// publisher's trace. Deliveries finish even during shutdown, so a stop does
// not by itself cause duplicates.
func (d *Dispatcher) handle(msg jetstream.Msg) {
	ctx := broker.ExtractTrace(context.Background(), msg.Headers())
	ctx, span := tracer.Start(ctx, "process "+broker.Stream, trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			semconv.MessagingSystemNameKey.String("nats"),
			semconv.MessagingDestinationName(msg.Subject()),
			semconv.MessagingConsumerGroupName(broker.Consumer)))
	defer span.End()
	inFlight.Add(ctx, 1)
	defer inFlight.Add(ctx, -1)
	log := logging.WithTrace(ctx, d.Log)

	var e event.Event
	if err := json.Unmarshal(msg.Data(), &e); err != nil {
		span.SetStatus(codes.Error, "malformed event")
		log.Error("drop malformed event", zap.String("subject", msg.Subject()), zap.Error(err))
		d.settle(ctx, msg.Term(), "term", log)
		return
	}
	span.SetAttributes(semconv.MessagingMessageID(e.ID))
	if meta, err := msg.Metadata(); err == nil {
		span.SetAttributes(attribute.Int64("messaging.nats.num_delivered", int64(meta.NumDelivered)))
		if meta.NumDelivered > 1 {
			redeliveries.Add(ctx, 1)
			log.Warn("event redelivered", zap.String("event_id", e.ID), zap.String("event_type", e.Type),
				zap.Uint64("num_delivered", meta.NumDelivered))
		}
	}

	if _, err := d.Deliverer.Deliver(ctx, e, msg.Data()); err != nil {
		span.SetStatus(codes.Error, "process event")
		log.Error("process event", zap.String("event_id", e.ID), zap.Error(err))
		d.settle(ctx, msg.NakWithDelay(nakDelay), "nak", log)
		return
	}

	fault.Crash(fault.AfterDeliveryBeforeAck)
	d.settle(ctx, msg.Ack(), "ack", log)
}

func (d *Dispatcher) settle(ctx context.Context, err error, result string, log *zap.Logger) {
	messagesTotal.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("webhook.dispatcher.result", result))
	if err != nil {
		log.Warn("settle message", zap.String("result", result), zap.Error(err))
	}
}

// observeBacklog runs on every metric export and asks the broker for the
// consumer state.
func (d *Dispatcher) observeBacklog(ctx context.Context, o metric.Observer) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	info, err := d.Consumer.Info(ctx)
	if err != nil {
		return nil
	}
	consumer := attribute.String("consumer", info.Name)
	o.ObserveInt64(backlog, int64(info.NumPending), metric.WithAttributes(consumer, attribute.String("state", "pending")))
	o.ObserveInt64(backlog, int64(info.NumAckPending), metric.WithAttributes(consumer, attribute.String("state", "ack_pending")))
	return nil
}

func (d *Dispatcher) observeInbox(ctx context.Context, o metric.Observer) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, bytes, err := d.Inbox.InboxSize(ctx)
	if err != nil {
		return nil
	}
	attrs := metric.WithAttributes(attribute.String("mode", d.Mode))
	o.ObserveInt64(inboxRows, rows, attrs)
	o.ObserveInt64(inboxSize, bytes, attrs)
	return nil
}

// purgeInbox deletes expired inbox rows every minute. Replicas may purge
// concurrently; they delete disjoint or already-deleted rows.
func (d *Dispatcher) purgeInbox(ctx context.Context) {
	t := time.NewTicker(purgeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		n, err := d.Inbox.PurgeInbox(ctx, broker.Consumer, d.InboxRetention, purgeBatch)
		if n > 0 {
			inboxPurged.Add(ctx, n, metric.WithAttributes(attribute.String("mode", d.Mode)))
			d.Log.Info("purged inbox rows", zap.Int64("rows", n), zap.Duration("retention", d.InboxRetention))
		}
		if err != nil && ctx.Err() == nil {
			d.Log.Warn("purge inbox", zap.Error(err))
		}
	}
}
