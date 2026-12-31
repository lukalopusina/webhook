// Command webhook-dispatcher consumes business events from NATS JetStream and
// delivers their webhooks. It is used by the asynchronous pipeline modes.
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

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/delivery"
	"github.com/lukalopusina/webhook-platform/platform/env"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/mode"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
	"github.com/lukalopusina/webhook-platform/services/webhook-dispatcher/internal/dispatcher"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "webhook-dispatcher:", err)
		os.Exit(1)
	}
}

func run() error {
	var l env.Loader
	var (
		addr            = l.String("HTTP_ADDR", ":8081")
		databaseURL     = l.String("DATABASE_URL", "postgres://webhooks:webhooks@localhost:15432/webhooks?sslmode=disable")
		maxConns        = l.Int("DB_MAX_CONNS", 20)
		natsURL         = l.String("NATS_URL", "nats://localhost:14222")
		pipelineMode    = l.String("PIPELINE_MODE", mode.AsyncDirect)
		concurrency     = l.Int("DISPATCHER_CONCURRENCY", 32)
		webhookTimeout  = l.Duration("WEBHOOK_TIMEOUT", 10*time.Second)
		allowedHosts    = l.String("WEBHOOK_ALLOWED_HOSTS", "")
		shutdownTimeout = l.Duration("SHUTDOWN_TIMEOUT", 30*time.Second)
		crashAt         = l.String("FAULT_CRASH_AT", "")
		crashP          = l.Float("FAULT_CRASH_PROBABILITY", 1)
		logLevel        = l.String("LOG_LEVEL", "info")
		propagateTrace  = l.Bool("WEBHOOK_PROPAGATE_TRACE", false)
		inboxRetention  = l.Duration("INBOX_RETENTION", 24*time.Hour)
	)
	l.Check(inboxRetention >= time.Minute, "INBOX_RETENTION must be >= 1m")
	l.Check(mode.Valid(pipelineMode), "PIPELINE_MODE must be one of %v", mode.All)
	l.Check(maxConns > 0, "DB_MAX_CONNS must be > 0")
	l.Check(concurrency > 0, "DISPATCHER_CONCURRENCY must be > 0")
	l.Check(webhookTimeout > 0, "WEBHOOK_TIMEOUT must be > 0")
	if err := l.Err(); err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log, err := logging.New("webhook-dispatcher", logLevel)
	if err != nil {
		return err
	}
	defer func() { _ = log.Sync() }()
	if err := fault.Configure(crashAt, crashP, log); err != nil {
		return err
	}
	flushTelemetry, err := telemetry.Setup(context.Background(), "webhook-dispatcher", log)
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

	nc, js, err := broker.Connect(ctx, natsURL, "webhook-dispatcher", log)
	if err != nil {
		return err
	}
	defer nc.Close()
	// Events are delivered in parallel to all endpoints, so one event takes at
	// most about one webhook timeout plus database work.
	consumer, err := broker.DispatcherConsumer(ctx, js, webhookTimeout+20*time.Second, concurrency*4)
	if err != nil {
		return fmt.Errorf("create consumer: %w", err)
	}

	store := webhook.NewStore(database)
	d := &dispatcher.Dispatcher{
		Consumer:    consumer,
		Deliverer:   delivery.New(pipelineMode, store, webhook.NewSender(webhookTimeout, propagateTrace, webhook.NewGuard(allowedHosts)), log),
		Concurrency: concurrency,
		Log:         log,
		Mode:        pipelineMode,
	}
	inbox := mode.UsesInbox(pipelineMode)
	if inbox {
		d.Deliverer.WithInbox(broker.Consumer)
		if mode.UsesJobs(pipelineMode) {
			d.Deliverer.WithJobs()
		}
		d.Inbox, d.InboxRetention = store, inboxRetention
	}

	e := httpx.New(log)
	httpx.Health(e)
	e.GET("/readyz", func(c *echo.Context) error {
		pingCtx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
		defer cancel()
		if err := database.PingContext(pingCtx); err != nil {
			return httpx.NewError(http.StatusServiceUnavailable, "not_ready", "database: %v", err)
		}
		if !nc.IsConnected() {
			return httpx.NewError(http.StatusServiceUnavailable, "not_ready", "nats: %s", nc.Status())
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

	log.Info("starting", zap.String("pipeline_mode", pipelineMode), zap.Int("concurrency", concurrency),
		zap.Duration("webhook_timeout", webhookTimeout), zap.Bool("inbox", inbox), zap.Bool("jobs", mode.UsesJobs(pipelineMode)))
	runErr := d.Run(runCtx)
	log.Info("dispatcher stopped")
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
