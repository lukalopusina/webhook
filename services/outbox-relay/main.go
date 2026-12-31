// Command outbox-relay publishes events from the transactional outbox
// (commerce.outbox) to NATS JetStream. It is used from stage 3 on.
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
	"github.com/lukalopusina/webhook-platform/platform/env"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/mode"
	"github.com/lukalopusina/webhook-platform/platform/outbox"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/services/outbox-relay/internal/relay"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "outbox-relay:", err)
		os.Exit(1)
	}
}

func run() error {
	var l env.Loader
	var (
		addr            = l.String("HTTP_ADDR", ":8082")
		databaseURL     = l.String("DATABASE_URL", "postgres://webhooks:webhooks@localhost:15432/webhooks?sslmode=disable")
		maxConns        = l.Int("DB_MAX_CONNS", 5)
		natsURL         = l.String("NATS_URL", "nats://localhost:14222")
		pipelineMode    = l.String("PIPELINE_MODE", mode.Outbox)
		batchSize       = l.Int("OUTBOX_BATCH_SIZE", 100)
		pollInterval    = l.Duration("OUTBOX_POLL_INTERVAL", 100*time.Millisecond)
		notify          = l.Bool("OUTBOX_NOTIFY", false)
		retention       = l.Duration("OUTBOX_RETENTION", time.Hour)
		publishTimeout  = l.Duration("PUBLISH_TIMEOUT", 5*time.Second)
		shutdownTimeout = l.Duration("SHUTDOWN_TIMEOUT", 30*time.Second)
		crashAt         = l.String("FAULT_CRASH_AT", "")
		crashP          = l.Float("FAULT_CRASH_PROBABILITY", 1)
		logLevel        = l.String("LOG_LEVEL", "info")
	)
	l.Check(mode.UsesOutbox(pipelineMode), "PIPELINE_MODE must be an outbox mode (%s, %s, %s)",
		mode.Outbox, mode.OutboxInbox, mode.DurableJobs)
	l.Check(batchSize > 0 && batchSize <= 1000, "OUTBOX_BATCH_SIZE must be within [1, 1000]")
	l.Check(pollInterval > 0, "OUTBOX_POLL_INTERVAL must be > 0")
	l.Check(retention >= time.Minute, "OUTBOX_RETENTION must be >= 1m")
	l.Check(publishTimeout > 0, "PUBLISH_TIMEOUT must be > 0")
	if err := l.Err(); err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log, err := logging.New("outbox-relay", logLevel)
	if err != nil {
		return err
	}
	defer func() { _ = log.Sync() }()
	if err := fault.Configure(crashAt, crashP, log); err != nil {
		return err
	}
	flushTelemetry, err := telemetry.Setup(context.Background(), "outbox-relay", log)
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

	nc, js, err := broker.Connect(ctx, natsURL, "outbox-relay", log)
	if err != nil {
		return err
	}
	defer nc.Close()

	r := &relay.Relay{
		DB:             database,
		JetStream:      js,
		Mode:           pipelineMode,
		BatchSize:      batchSize,
		PollInterval:   pollInterval,
		PublishTimeout: publishTimeout,
		Retention:      retention,
		Log:            log,
	}
	if notify {
		r.Wake = outbox.Listen(ctx, databaseURL, log)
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

	log.Info("starting", zap.String("pipeline_mode", pipelineMode), zap.Int("batch_size", batchSize),
		zap.Duration("poll_interval", pollInterval), zap.Bool("notify", notify), zap.Duration("retention", retention))
	runErr := r.Run(runCtx)
	log.Info("relay stopped")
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
