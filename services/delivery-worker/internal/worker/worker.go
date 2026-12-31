// Package worker sends durable delivery jobs (stage 5 and later). Any number
// of workers share the job table: each claims due jobs under a lease with
// FOR UPDATE SKIP LOCKED, sends them without holding a transaction open, and
// records the result only if it still owns the lease.
package worker

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/delivery"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/isolation"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/retry"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
)

const (
	scope      = "github.com/lukalopusina/webhook-platform/services/delivery-worker/internal/worker"
	purgeEvery = time.Minute
	purgeBatch = 1000
	errorPause = time.Second
)

var (
	tracer = otel.Tracer(scope)
	meter  = otel.Meter(scope)

	claimed = telemetry.Must(meter.Int64Counter("webhook.worker.claimed",
		metric.WithDescription("Jobs claimed; recovered = the previous lease expired without a result.")))

	staleResults = telemetry.Must(meter.Int64Counter("webhook.worker.stale_results",
		metric.WithDescription("Attempt results discarded because the lease had expired and the job was claimed again.")))

	inFlight = telemetry.Must(meter.Int64UpDownCounter("webhook.worker.in_flight",
		metric.WithDescription("Jobs currently being attempted by this worker.")))

	transitions = telemetry.Must(meter.Int64Counter("webhook.delivery.transitions",
		metric.WithDescription("Job state after an attempt: succeeded, retrying, or failed (terminal), with the reason.")))

	attemptsPerDelivery = telemetry.Must(meter.Int64Histogram("webhook.delivery.attempts_per_delivery",
		metric.WithDescription("Attempts a delivery needed to reach a final state (retry amplification)."),
		metric.WithExplicitBucketBoundaries(1, 2, 3, 4, 5, 6, 8, 10, 15, 20)))

	completion = telemetry.Must(meter.Float64Histogram("webhook.delivery.completion",
		metric.WithDescription("Time from the business event to the final state of a delivery."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(telemetry.LagBuckets...)))

	retryDelay = telemetry.Must(meter.Float64Histogram("webhook.delivery.retry.delay",
		metric.WithDescription("Scheduled wait before the next attempt."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(telemetry.LagBuckets...)))

	queueGauge = telemetry.Must(meter.Int64ObservableGauge("webhook.delivery.queue",
		metric.WithDescription("Open jobs by state: due (waiting for a worker), scheduled (waiting for retry time), leased.")))

	oldestDue = telemetry.Must(meter.Float64ObservableGauge("webhook.delivery.queue.oldest_due",
		metric.WithDescription("How long the oldest due job has waited for a worker."),
		metric.WithUnit("s")))

	claimDuration = telemetry.Must(meter.Float64Histogram("webhook.worker.claim.duration",
		metric.WithDescription("Duration of one claim query, including waiting for the isolation claim lock."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(telemetry.DurationBuckets...)))

	deferred = telemetry.Must(meter.Int64Counter("webhook.delivery.deferred",
		metric.WithDescription("Claimed jobs put back unsent by the per-endpoint recovery rate limit.")))

	purged = telemetry.Must(meter.Int64Counter("webhook.delivery.purged",
		metric.WithDescription("Finished deliveries deleted after DELIVERY_RETENTION.")))
)

type Worker struct {
	Store        *webhook.Store
	Sender       *webhook.Sender
	Policy       retry.Policy
	Owner        string
	Mode         string
	Concurrency  int
	PollInterval time.Duration
	Lease        time.Duration
	Retention    time.Duration
	Log          *zap.Logger

	// Isolation is an isolation mode; MerchantMaxInFlight applies to
	// isolation.Concurrency.
	Isolation           string
	MerchantMaxInFlight int
	// PerMerchantMetrics adds a merchant label to the completion and
	// transition metrics. Keep it off when merchants are unbounded.
	PerMerchantMetrics bool

	// WakeOnFree claims again as soon as a slot frees instead of after
	// PollInterval when an isolated claim left slots empty: the empty slots
	// may then be due to a merchant limit rather than to an empty queue.
	WakeOnFree bool
	// LogClaims logs every claim with its duration, for exact percentiles.
	LogClaims bool
	// Recovery, if set, limits the request rate to recently failed endpoints.
	Recovery *RecoveryLimiter
}

// Run claims and sends jobs until ctx is cancelled, then waits for the
// attempts in progress so their results are recorded.
func (w *Worker) Run(ctx context.Context) error {
	reg, err := meter.RegisterCallback(w.observeQueue, queueGauge, oldestDue)
	if err != nil {
		return err
	}
	defer func() { _ = reg.Unregister() }()
	go w.purgeLoop(ctx)

	slots := make(chan struct{}, w.Concurrency)
	for range w.Concurrency {
		slots <- struct{}{}
	}
	freed := make(chan struct{}, 1)
	var wg sync.WaitGroup
	defer wg.Wait()

	for ctx.Err() == nil {
		free := len(slots)
		if free == 0 {
			select {
			case <-ctx.Done():
			case <-freed:
			}
			continue
		}
		jobs, err := w.claim(ctx, free)
		if err != nil {
			if ctx.Err() == nil {
				w.Log.Warn("claim jobs", zap.Error(err))
				sleep(ctx, errorPause)
			}
			continue
		}
		for _, j := range jobs {
			<-slots
			wg.Go(func() {
				w.process(j)
				slots <- struct{}{}
				select {
				case freed <- struct{}{}:
				default:
				}
			})
		}
		if len(jobs) < free {
			if w.WakeOnFree && w.Isolation != isolation.None {
				select {
				case <-ctx.Done():
				case <-freed:
				case <-time.After(w.PollInterval):
				}
			} else {
				sleep(ctx, w.PollInterval)
			}
		}
	}
	return nil
}

func (w *Worker) claim(ctx context.Context, free int) (jobs []webhook.Job, err error) {
	start := time.Now()
	defer func() {
		d := time.Since(start)
		claimDuration.Record(ctx, d.Seconds(), metric.WithAttributes(
			attribute.String("mode", w.Mode), attribute.String("isolation", w.Isolation)))
		if w.LogClaims {
			w.Log.Info("claim", zap.Float64("claim_ms", float64(d.Microseconds())/1000),
				zap.Int("free", free), zap.Int("claimed", len(jobs)), zap.String("isolation", w.Isolation))
		}
	}()
	if w.Isolation == isolation.None {
		return w.Store.ClaimJobs(ctx, w.Owner, w.Lease, free)
	}
	return w.Store.ClaimJobsPerMerchant(ctx, w.Owner, w.Lease, free,
		func(loads []webhook.MerchantLoad) (map[string]int, error) {
			in := make([]isolation.Load, len(loads))
			for i, l := range loads {
				in[i] = isolation.Load{MerchantID: l.MerchantID, Due: l.Due, InFlight: l.InFlight}
			}
			return isolation.Allocate(w.Isolation, in, free, w.MerchantMaxInFlight)
		})
}

// process runs one attempt. It is not cancelled by shutdown: the attempt is
// bounded by the webhook timeout, and finishing it avoids a duplicate send.
func (w *Worker) process(j webhook.Job) {
	ctx := context.Background()
	if w.Recovery != nil && j.Enabled && j.RetryAttempt() <= w.Policy.MaxAttempts {
		if wait := w.Recovery.Admit(j.ID, j.EndpointID, time.Now()); wait > 0 {
			w.deferJob(ctx, j, wait)
			return
		}
	}
	if j.Traceparent != nil {
		ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier{"traceparent": *j.Traceparent})
	}
	ctx, span := tracer.Start(ctx, "deliver "+j.EventType, trace.WithAttributes(
		attribute.String("webhook.delivery.id", j.ID),
		attribute.String("webhook.event.id", j.EventID),
		attribute.String("webhook.merchant.id", j.MerchantID),
		attribute.Int("webhook.delivery.attempt", j.Attempt),
		attribute.Bool("webhook.worker.recovered", j.Recovered)))
	defer span.End()
	modeAttr := attribute.String("mode", w.Mode)
	inFlight.Add(ctx, 1, metric.WithAttributes(modeAttr))
	defer inFlight.Add(ctx, -1, metric.WithAttributes(modeAttr))
	claimed.Add(ctx, 1, metric.WithAttributes(modeAttr, attribute.Bool("recovered", j.Recovered)))
	log := logging.WithTrace(ctx, w.Log).With(zap.String("delivery_id", j.ID), zap.String("event_id", j.EventID),
		zap.String("merchant_id", j.MerchantID), zap.String("endpoint_id", j.EndpointID), zap.Int("attempt", j.Attempt))
	if j.Recovered {
		log.Warn("recovered job with expired lease")
	}

	var a webhook.Attempt
	switch {
	case j.RetryAttempt() > w.Policy.MaxAttempts:
		// Every attempt so far lost its lease without a result (worker crashes
		// or responses slower than the lease); stop instead of looping.
		a = webhook.Attempt{Number: j.Attempt, StartedAt: time.Now().UTC(), Error: "attempts exhausted by expired leases"}
	case j.Enabled:
		a = w.Sender.Send(ctx, j.Endpoint(), j.ID, j.Payload, j.Attempt)
		if w.Recovery != nil && !a.Succeeded() && retry.Retryable(a.StatusCode) {
			w.Recovery.Failed(j.EndpointID, time.Now())
		}
		fault.Crash(fault.AfterSendBeforeRecord)
		delivery.ObserveAttempt(ctx, w.Mode, j.OccurredAt, a)
	default:
		a = webhook.Attempt{Number: j.Attempt, StartedAt: time.Now().UTC(), Error: "endpoint disabled"}
	}

	status, reason, next := w.decide(j, a)
	owned, err := w.Store.CompleteJob(ctx, j, w.Owner, a, status, next)
	if err != nil {
		// The lease expires and another claim retries the job.
		span.SetStatus(codes.Error, "record result")
		log.Error("record attempt result", zap.Error(err))
		return
	}
	if !owned {
		staleResults.Add(ctx, 1, metric.WithAttributes(modeAttr))
		log.Warn("lease lost before the result was recorded; result discarded", zap.String("status", status))
		return
	}

	span.SetAttributes(attribute.String("webhook.delivery.status", status), attribute.String("webhook.delivery.reason", reason))
	attrs := []attribute.KeyValue{modeAttr, attribute.String("isolation", w.Isolation)}
	if w.PerMerchantMetrics {
		attrs = append(attrs, attribute.String("merchant_id", j.MerchantID))
	}
	transitions.Add(ctx, 1, metric.WithAttributes(append(attrs, attribute.String("status", status), attribute.String("reason", reason))...))
	fields := []zap.Field{zap.String("status", status), zap.String("reason", reason),
		zap.Int("status_code", a.StatusCode), zap.Float64("duration_ms", a.DurationMS)}
	switch status {
	case webhook.StatusRetrying:
		delay := time.Until(next)
		retryDelay.Record(ctx, delay.Seconds(), metric.WithAttributes(modeAttr, attribute.String("strategy", w.Policy.Strategy)))
		log.Info("delivery attempt failed, retry scheduled", append(fields, zap.Duration("retry_in", delay), zap.String("error", a.Error))...)
	default:
		final := metric.WithAttributes(append(attrs, attribute.String("status", status), attribute.String("strategy", w.Policy.Strategy))...)
		attemptsPerDelivery.Record(ctx, int64(j.Attempt), final)
		completion.Record(ctx, time.Since(j.OccurredAt).Seconds(), final)
		if status == webhook.StatusFailed {
			span.SetStatus(codes.Error, "delivery failed")
			log.Warn("delivery failed permanently", append(fields, zap.String("error", a.Error))...)
		} else {
			log.Debug("webhook delivered", fields...)
		}
	}
}

func (w *Worker) deferJob(ctx context.Context, j webhook.Job, wait time.Duration) {
	owned, err := w.Store.DeferJob(ctx, j, w.Owner, wait)
	switch {
	case err != nil:
		// The lease expires and another claim takes the job.
		w.Log.Error("defer job", zap.String("delivery_id", j.ID), zap.Error(err))
	case owned:
		deferred.Add(ctx, 1, metric.WithAttributes(attribute.String("mode", w.Mode)))
	}
}

// decide maps an attempt to the job's next state and, for retries, its time.
func (w *Worker) decide(j webhook.Job, a webhook.Attempt) (status, reason string, next time.Time) {
	switch {
	case a.Succeeded():
		return webhook.StatusSucceeded, "success", time.Time{}
	case j.RetryAttempt() > w.Policy.MaxAttempts:
		return webhook.StatusFailed, "leases_expired", time.Time{}
	case !j.Enabled:
		return webhook.StatusFailed, "endpoint_disabled", time.Time{}
	case !retry.Retryable(a.StatusCode):
		return webhook.StatusFailed, "not_retryable", time.Time{}
	case j.RetryAttempt() >= w.Policy.MaxAttempts:
		return webhook.StatusFailed, "attempts_exhausted", time.Time{}
	}
	return webhook.StatusRetrying, a.Outcome(), time.Now().Add(w.Policy.Delay(j.RetryAttempt(), a.RetryAfter))
}

func (w *Worker) observeQueue(ctx context.Context, o metric.Observer) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	q, err := w.Store.JobQueue(ctx)
	if err != nil {
		return nil
	}
	modeAttr := attribute.String("mode", w.Mode)
	o.ObserveInt64(queueGauge, q.Due, metric.WithAttributes(modeAttr, attribute.String("state", "due")))
	o.ObserveInt64(queueGauge, q.Scheduled, metric.WithAttributes(modeAttr, attribute.String("state", "scheduled")))
	o.ObserveInt64(queueGauge, q.Leased, metric.WithAttributes(modeAttr, attribute.String("state", "leased")))
	o.ObserveFloat64(oldestDue, q.OldestDueS, metric.WithAttributes(modeAttr))
	return nil
}

func (w *Worker) purgeLoop(ctx context.Context) {
	t := time.NewTicker(purgeEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if w.Recovery != nil {
			w.Recovery.Forget(time.Now(), w.Lease)
		}
		n, err := w.Store.PurgeDeliveries(ctx, w.Retention, purgeBatch)
		if n > 0 {
			purged.Add(ctx, n, metric.WithAttributes(attribute.String("mode", w.Mode)))
			w.Log.Info("purged finished deliveries", zap.Int64("rows", n), zap.Duration("retention", w.Retention))
		}
		if err != nil && ctx.Err() == nil {
			w.Log.Warn("purge deliveries", zap.Error(err))
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
