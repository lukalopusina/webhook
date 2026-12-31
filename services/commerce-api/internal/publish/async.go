package publish

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/delivery"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/mode"
)

// AsyncDirect is stage 2: after the business transaction commits, the API
// publishes the event to JetStream and returns; the dispatcher delivers it.
//
// The commit and the publish are two separate writes to two systems. If the
// process dies or the broker is unreachable between them, the order exists
// but its event is lost (the dual-write problem that stage 3 removes).
type AsyncDirect struct {
	js      jetstream.JetStream
	timeout time.Duration
}

func (p *AsyncDirect) Publish(ctx context.Context, e event.Event) (res Result, err error) {
	res = Result{Mode: mode.AsyncDirect, EventID: e.ID, Status: StatusQueued, Deliveries: []delivery.Outcome{}}
	done := begin(ctx, mode.AsyncDirect, e)
	defer func() { res.DurationMS = done(err) }()

	subject := broker.Subject(e)
	ctx, span := tracer.Start(ctx, "publish "+broker.Stream, trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			semconv.MessagingSystemNameKey.String("nats"),
			semconv.MessagingDestinationName(subject),
			semconv.MessagingMessageID(e.ID),
			attribute.String("webhook.event.type", e.Type)))
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "publish failed")
		}
		span.End()
	}()

	body, err := json.Marshal(e)
	if err != nil {
		return res, err
	}
	msg := &nats.Msg{Subject: subject, Data: body}
	broker.InjectTrace(ctx, msg)
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	ack, err := p.js.PublishMsg(ctx, msg, jetstream.WithMsgID(e.ID))
	if err != nil {
		return res, fmt.Errorf("publish to %s: %w", broker.Stream, err)
	}
	res.StreamSequence = ack.Sequence
	span.SetAttributes(attribute.Int64("messaging.nats.stream.sequence", int64(ack.Sequence)))
	return res, nil
}
