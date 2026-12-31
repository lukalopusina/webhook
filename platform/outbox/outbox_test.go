package outbox

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestHeadersRoundTrip(t *testing.T) {
	in := Headers{"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}
	v, err := in.Value()
	if err != nil {
		t.Fatal(err)
	}
	var out Headers
	if err := out.Scan([]byte(v.(string))); err != nil {
		t.Fatal(err)
	}
	if out["traceparent"] != in["traceparent"] {
		t.Fatalf("got %v, want %v", out, in)
	}

	if v, _ := Headers(nil).Value(); v != "{}" {
		t.Fatalf("nil headers stored as %v, want {}", v)
	}
	if err := out.Scan(nil); err != nil || out != nil {
		t.Fatalf("scan NULL: %v, %v", out, err)
	}
}

func TestRecordContext(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	rec := Record{Headers: Headers{"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}}
	sc := trace.SpanContextFromContext(rec.Context(context.Background()))
	if got := sc.TraceID().String(); got != "0af7651916cd43dd8448eb211c80319c" {
		t.Fatalf("trace id %s", got)
	}
	if !sc.IsRemote() || !sc.IsSampled() {
		t.Fatalf("span context %+v", sc)
	}
}
