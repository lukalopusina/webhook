package broker

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestTraceContextRoundTrip(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{1, 2, 3},
		SpanID:     trace.SpanID{4, 5, 6},
		TraceFlags: trace.FlagsSampled,
	})
	msg := &nats.Msg{Subject: "events.m.order.created"}
	InjectTrace(trace.ContextWithSpanContext(context.Background(), sc), msg)

	// The server delivers header names as they were published.
	received := nats.Header{"traceparent": msg.Header.Values("traceparent")}
	got := trace.SpanContextFromContext(ExtractTrace(context.Background(), received))
	if got.TraceID() != sc.TraceID() || got.SpanID() != sc.SpanID() || !got.IsRemote() {
		t.Fatalf("extracted %v, want trace %s span %s", got, sc.TraceID(), sc.SpanID())
	}
}
