// Package broker sets up the NATS JetStream stream and consumer that carry
// business events from the API to the webhook dispatcher.
package broker

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/event"
)

const (
	Stream   = "EVENTS"
	Consumer = "webhook-dispatcher"
	subjects = "events.>"
)

// Subject is events.<merchant_id>.<event type>, so consumers can filter by
// merchant or type later without changing publishers.
func Subject(e event.Event) string {
	return "events." + e.MerchantID + "." + e.Type
}

// InjectTrace writes the trace context of ctx into the message headers
// (traceparent), so the consumer continues the producer's trace.
func InjectTrace(ctx context.Context, msg *nats.Msg) {
	if msg.Header == nil {
		msg.Header = nats.Header{}
	}
	otel.GetTextMapPropagator().Inject(ctx, headerCarrier(msg.Header))
}

// ExtractTrace returns ctx carrying the trace context found in h, if any.
func ExtractTrace(ctx context.Context, h nats.Header) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, headerCarrier(h))
}

// headerCarrier uses header names exactly as given. NATS headers are
// case-sensitive, so propagation.HeaderCarrier, which canonicalizes names
// the HTTP way (Traceparent), would not find "traceparent" on receipt.
type headerCarrier nats.Header

func (c headerCarrier) Get(key string) string { return nats.Header(c).Get(key) }
func (c headerCarrier) Set(key, value string) { nats.Header(c).Set(key, value) }

func (c headerCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return keys
}

// Connect opens a connection that reconnects forever and makes sure the
// stream exists, retrying until NATS answers or ctx ends.
func Connect(ctx context.Context, url, name string, log *zap.Logger) (*nats.Conn, jetstream.JetStream, error) {
	nc, err := nats.Connect(url,
		nats.Name(name),
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		// Without this, publishes made while disconnected wait in a client
		// buffer and reach the stream after reconnecting, even though the
		// caller already saw a timeout. Failing fast keeps "not published"
		// truthful, which the event-loss measurements rely on.
		nats.ReconnectBufSize(-1),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			log.Warn("nats disconnected", zap.Error(err))
		}),
		nats.ReconnectHandler(func(c *nats.Conn) {
			log.Info("nats reconnected", zap.String("url", c.ConnectedUrl()))
		}),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to nats: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, err
	}

	for attempt := 1; ; attempt++ {
		err = ensureStream(ctx, js)
		if err == nil {
			return nc, js, nil
		}
		if attempt == 30 {
			nc.Close()
			return nil, nil, fmt.Errorf("create stream %s: %w", Stream, err)
		}
		log.Warn("waiting for nats", zap.Int("attempt", attempt), zap.Error(err))
		select {
		case <-ctx.Done():
			nc.Close()
			return nil, nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func ensureStream(ctx context.Context, js jetstream.JetStream) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:      Stream,
		Subjects:  []string{subjects},
		Storage:   jetstream.FileStorage,
		Retention: jetstream.LimitsPolicy,
		MaxAge:    7 * 24 * time.Hour,
		// Publishes carry the event ID as Nats-Msg-Id; the broker drops a
		// repeated publish of the same event within this window.
		Duplicates: 2 * time.Minute,
		Replicas:   1,
	})
	return err
}

// DispatcherConsumer creates or updates the durable pull consumer shared by
// all dispatcher replicas. ackWait must exceed the time needed to deliver one
// event, otherwise slow deliveries are redelivered while still in progress.
func DispatcherConsumer(ctx context.Context, js jetstream.JetStream, ackWait time.Duration, maxAckPending int) (jetstream.Consumer, error) {
	return js.CreateOrUpdateConsumer(ctx, Stream, jetstream.ConsumerConfig{
		Durable:       Consumer,
		FilterSubject: subjects,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       ackWait,
		MaxAckPending: maxAckPending,
		DeliverPolicy: jetstream.DeliverAllPolicy,
	})
}
