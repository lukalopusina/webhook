// Package telemetry sets up OpenTelemetry tracing and metrics for a service.
// Both are exported over OTLP/HTTP and configured with the standard OTEL_*
// environment variables, for example:
//
//	OTEL_EXPORTER_OTLP_ENDPOINT   collector address (http://otel-collector:4318)
//	OTEL_TRACES_SAMPLER(_ARG)     e.g. parentbased_traceidratio with 0.01
//	OTEL_METRIC_EXPORT_INTERVAL   metric push interval in milliseconds
//	OTEL_SDK_DISABLED=true        no export; instrumentation becomes a no-op
//
// Logs are not exported from the process: services write JSON to stdout and
// the collector reads the container log files.
package telemetry

import (
	"context"
	"errors"
	"math"
	"os"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.uber.org/zap"
)

// Setup installs the global tracer provider, meter provider, and W3C trace
// context propagator. The returned function flushes buffered spans and
// metrics and stops the exporters; call it on shutdown.
func Setup(ctx context.Context, service string, log *zap.Logger) (func(), error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		log.Warn("opentelemetry", zap.Error(err))
	}))
	if os.Getenv("OTEL_SDK_DISABLED") == "true" {
		log.Info("opentelemetry disabled")
		return func() {}, nil
	}

	// The instance ID keeps series of service replicas apart; in Compose the
	// hostname is the container ID.
	host, _ := os.Hostname()
	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName(service), semconv.ServiceInstanceID(host)),
		resource.WithFromEnv(),
	)
	if err != nil {
		return nil, err
	}

	traceExp, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(traceExp), sdktrace.WithResource(res))

	metricExp, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, err
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp)), sdkmetric.WithResource(res))

	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	if err := runtime.Start(); err != nil {
		return nil, err
	}
	log.Info("opentelemetry enabled", zap.String("endpoint", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")),
		zap.String("traces_sampler", os.Getenv("OTEL_TRACES_SAMPLER")), zap.String("traces_sampler_arg", os.Getenv("OTEL_TRACES_SAMPLER_ARG")))

	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx)); err != nil {
			log.Warn("flush telemetry", zap.Error(err))
		}
	}, nil
}

// Must panics on instrument creation errors, which only happen for invalid
// names or options, i.e. programming errors.
func Must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// DurationBuckets are histogram boundaries in seconds from 1 ms to 60 s,
// spaced exponentially, for request, publish, and attempt durations.
var DurationBuckets = ExponentialBuckets(0.001, 60, 20)

// LagBuckets reach 10 minutes, for end-to-end delays including redeliveries.
var LagBuckets = ExponentialBuckets(0.001, 600, 24)

// ExponentialBuckets returns count boundaries from min to max with a constant factor.
func ExponentialBuckets(min, max float64, count int) []float64 {
	factor := math.Pow(max/min, 1/float64(count-1))
	b := make([]float64, count)
	for i := range b {
		b[i] = min * math.Pow(factor, float64(i))
	}
	return b
}
