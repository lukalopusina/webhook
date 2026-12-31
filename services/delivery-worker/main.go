// Command delivery-worker sends durable delivery jobs with retries. It is used
// from stage 5 on; replicas share the job table in PostgreSQL.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/env"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/id"
	"github.com/lukalopusina/webhook-platform/platform/isolation"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/mode"
	"github.com/lukalopusina/webhook-platform/platform/retry"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
	"github.com/lukalopusina/webhook-platform/services/delivery-worker/internal/worker"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "delivery-worker:", err)
		os.Exit(1)
	}
}

func run() error {
	var l env.Loader
	var (
		addr            = l.String("HTTP_ADDR", ":8083")
		databaseURL     = l.String("DATABASE_URL", "postgres://webhooks:webhooks@localhost:15432/webhooks?sslmode=disable")
		maxConns        = l.Int("DB_MAX_CONNS", 10)
		pipelineMode    = l.String("PIPELINE_MODE", mode.DurableJobs)
		concurrency     = l.Int("WORKER_CONCURRENCY", 32)
		pollInterval    = l.Duration("WORKER_POLL_INTERVAL", 100*time.Millisecond)
		lease           = l.Duration("WORKER_LEASE", 30*time.Second)
		webhookTimeout  = l.Duration("WEBHOOK_TIMEOUT", 10*time.Second)
		allowedHosts    = l.String("WEBHOOK_ALLOWED_HOSTS", "")
		propagateTrace  = l.Bool("WEBHOOK_PROPAGATE_TRACE", false)
		strategy        = l.String("RETRY_STRATEGY", retry.ExponentialJitter)
		retryBase       = l.Duration("RETRY_BASE", time.Second)
		retryMax        = l.Duration("RETRY_MAX", time.Minute)
		maxAttempts     = l.Int("DELIVERY_MAX_ATTEMPTS", 8)
		honorRetryAfter = l.Bool("RETRY_HONOR_RETRY_AFTER", true)
		retention       = l.Duration("DELIVERY_RETENTION", 7*24*time.Hour)
		inboxRetention  = l.Duration("INBOX_RETENTION", 24*time.Hour)
		shutdownTimeout = l.Duration("SHUTDOWN_TIMEOUT", 30*time.Second)
		crashAt         = l.String("FAULT_CRASH_AT", "")
		crashP          = l.Float("FAULT_CRASH_PROBABILITY", 1)
		logLevel        = l.String("LOG_LEVEL", "info")
		isolationMode   = l.String("ISOLATION_MODE", isolation.None)
		maxInFlight     = l.Int("MERCHANT_MAX_IN_FLIGHT", 4)
		perMerchant     = l.Bool("METRICS_PER_MERCHANT", false)
		wakeOnFree      = l.Bool("WORKER_WAKE_ON_FREE", true)
		logClaims       = l.Bool("WORKER_LOG_CLAIMS", false)
		recoveryRate    = l.Float("ENDPOINT_RECOVERY_RATE", 0)
		recoveryWindow  = l.Duration("ENDPOINT_RECOVERY_WINDOW", 30*time.Second)
	)
	l.Check(isolation.Valid(isolationMode), "ISOLATION_MODE must be one of %v", isolation.Modes)
	l.Check(maxInFlight > 0, "MERCHANT_MAX_IN_FLIGHT must be > 0")
	l.Check(recoveryRate >= 0, "ENDPOINT_RECOVERY_RATE must be >= 0 (0: no limit)")
	l.Check(recoveryWindow > 0, "ENDPOINT_RECOVERY_WINDOW must be > 0")
	policy := retry.Policy{Strategy: strategy, Base: retryBase, Max: retryMax, MaxAttempts: maxAttempts, HonorRetryAfter: honorRetryAfter}
	l.Check(mode.UsesJobs(pipelineMode), "PIPELINE_MODE must be %s", mode.DurableJobs)
	l.Check(maxConns > 0, "DB_MAX_CONNS must be > 0")
	l.Check(concurrency > 0, "WORKER_CONCURRENCY must be > 0")
	l.Check(pollInterval > 0, "WORKER_POLL_INTERVAL must be > 0")
	l.Check(lease > 0, "WORKER_LEASE must be > 0")
	l.Check(webhookTimeout > 0, "WEBHOOK_TIMEOUT must be > 0")
	l.Check(policy.Validate() == nil, "%v", policy.Validate())
	// A late duplicate whose inbox row is gone would otherwise find no
	// delivery row and create the job again.
	l.Check(retention >= inboxRetention, "DELIVERY_RETENTION (%s) must be >= INBOX_RETENTION (%s)", retention, inboxRetention)
	if err := l.Err(); err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log, err := logging.New("delivery-worker", logLevel)
	if err != nil {
		return err
	}
	defer func() { _ = log.Sync() }()
	if err := fault.Configure(crashAt, crashP, log); err != nil {
		return err
	}
	if lease <= webhookTimeout {
		log.Warn("WORKER_LEASE is not longer than WEBHOOK_TIMEOUT: slow attempts lose their lease and are sent again",
			zap.Duration("lease", lease), zap.Duration("webhook_timeout", webhookTimeout))
	}
	flushTelemetry, err := telemetry.Setup(context.Background(), "delivery-worker", log)
	if err != nil {
		return err
	}
	defer flushTelemetry()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Connect(ctx, databaseURL, maxConns, log)
	if err != nil {
		return err
	}
	defer database.Close()

	host, _ := os.Hostname()
	w := &worker.Worker{
		Store:        webhook.NewStore(database),
		Sender:       webhook.NewSender(webhookTimeout, propagateTrace, webhook.NewGuard(allowedHosts)),
		Policy:       policy,
		Owner:        host + "/" + id.New("wrk"),
		Mode:         pipelineMode,
		Concurrency:  concurrency,
		PollInterval: pollInterval,
		Lease:        lease,
		Retention:    retention,
		Log:          log,

		Isolation:           isolationMode,
		MerchantMaxInFlight: maxInFlight,
		PerMerchantMetrics:  perMerchant,
		WakeOnFree:          wakeOnFree,
		LogClaims:           logClaims,
	}
	if recoveryRate > 0 {
		w.Recovery = worker.NewRecoveryLimiter(recoveryRate, recoveryWindow)
	}

	e := httpx.New(log)
	httpx.Health(e)
	e.GET("/readyz", func(c *echo.Context) error {
		pingCtx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
		defer cancel()
		if err := database.PingContext(pingCtx); err != nil {
			return httpx.NewError(http.StatusServiceUnavailable, "not_ready", "database: %v", err)
		}
		return c.NoContent(http.StatusNoContent)
	})
	srv := &http.Server{Addr: addr, Handler: e, ReadHeaderTimeout: 5 * time.Second}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpx.Serve(runCtx, srv, 5*time.Second, log)
		cancel()
	}()

	log.Info("starting", zap.String("pipeline_mode", pipelineMode), zap.String("owner", w.Owner),
		zap.Int("concurrency", concurrency), zap.Duration("lease", lease), zap.Duration("webhook_timeout", webhookTimeout),
		zap.String("retry_strategy", strategy), zap.Duration("retry_base", retryBase), zap.Duration("retry_max", retryMax),
		zap.Int("max_attempts", maxAttempts), zap.Bool("honor_retry_after", honorRetryAfter),
		zap.String("isolation", isolationMode), zap.Int("merchant_max_in_flight", maxInFlight),
		zap.Bool("wake_on_free", wakeOnFree), zap.Float64("endpoint_recovery_rate", recoveryRate),
		zap.Duration("endpoint_recovery_window", recoveryWindow))
	runErr := w.Run(runCtx)
	log.Info("worker stopped")
	cancel()

	select {
	case err := <-serveErr:
		if runErr != nil {
			return runErr
		}
		return err
	case <-time.After(shutdownTimeout):
		return runErr
	}
}
