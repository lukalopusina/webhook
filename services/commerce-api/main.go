// Command commerce-api serves the commerce and merchant API and hands
// committed business events to the pipeline selected by PIPELINE_MODE.
// The schema is applied separately by the migrate command.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/env"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/mode"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
	"github.com/lukalopusina/webhook-platform/services/commerce-api/internal/api"
	"github.com/lukalopusina/webhook-platform/services/commerce-api/internal/commerce"
	"github.com/lukalopusina/webhook-platform/services/commerce-api/internal/publish"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "commerce-api:", err)
		os.Exit(1)
	}
}

func run() error {
	var l env.Loader
	var (
		addr            = l.String("HTTP_ADDR", ":8080")
		databaseURL     = l.String("DATABASE_URL", "postgres://webhooks:webhooks@localhost:15432/webhooks?sslmode=disable")
		maxConns        = l.Int("DB_MAX_CONNS", 20)
		natsURL         = l.String("NATS_URL", "nats://localhost:14222")
		pipelineMode    = l.String("PIPELINE_MODE", mode.Sync)
		webhookTimeout  = l.Duration("WEBHOOK_TIMEOUT", 10*time.Second)
		allowedHosts    = l.String("WEBHOOK_ALLOWED_HOSTS", "")
		operatorToken   = l.String("API_OPERATOR_TOKEN", "")
		publishTimeout  = l.Duration("PUBLISH_TIMEOUT", 5*time.Second)
		shutdownTimeout = l.Duration("SHUTDOWN_TIMEOUT", 30*time.Second)
		crashAt         = l.String("FAULT_CRASH_AT", "")
		crashP          = l.Float("FAULT_CRASH_PROBABILITY", 1)
		logLevel        = l.String("LOG_LEVEL", "info")
		propagateTrace  = l.Bool("WEBHOOK_PROPAGATE_TRACE", false)
		outboxNotify    = l.Bool("OUTBOX_NOTIFY", false)
	)
	l.Check(mode.Valid(pipelineMode), "PIPELINE_MODE must be one of %v", mode.All)
	l.Check(maxConns > 0, "DB_MAX_CONNS must be > 0")
	l.Check(webhookTimeout > 0, "WEBHOOK_TIMEOUT must be > 0")
	l.Check(publishTimeout > 0, "PUBLISH_TIMEOUT must be > 0")
	l.Check(operatorToken == "" || len(operatorToken) >= 16, "API_OPERATOR_TOKEN must be at least 16 characters")
	if err := l.Err(); err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log, err := logging.New("commerce-api", logLevel)
	if err != nil {
		return err
	}
	defer func() { _ = log.Sync() }()
	if err := fault.Configure(crashAt, crashP, log); err != nil {
		return err
	}
	flushTelemetry, err := telemetry.Setup(context.Background(), "commerce-api", log)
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

	guard := webhook.NewGuard(allowedHosts)
	deps := publish.Deps{
		Webhooks:       webhook.NewStore(database),
		Sender:         webhook.NewSender(webhookTimeout, propagateTrace, guard),
		PublishTimeout: publishTimeout,
		OutboxNotify:   outboxNotify,
		Log:            log,
	}
	var nc *nats.Conn
	if mode.APIPublishes(pipelineMode) {
		nc, deps.JetStream, err = broker.Connect(ctx, natsURL, "commerce-api", log)
		if err != nil {
			return err
		}
		defer nc.Close()
	}
	pub, err := publish.New(pipelineMode, deps)
	if err != nil {
		return err
	}
	// Outbox modes write the event inside the order transaction.
	var events commerce.EventWriter
	if w, ok := pub.(commerce.EventWriter); ok {
		events = w
	}

	srv := &http.Server{
		Addr: addr,
		Handler: (&api.Server{
			DB:           database,
			NATS:         nc,
			Commerce:     commerce.NewStore(database, events),
			Webhooks:     deps.Webhooks,
			Pipeline:     pub,
			PipelineMode: pipelineMode,
			Auth:         api.NewAuth(operatorToken),
			Guard:        guard,
			Log:          log,
		}).Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	log.Info("starting", zap.String("pipeline_mode", pipelineMode), zap.Duration("webhook_timeout", webhookTimeout),
		zap.Bool("outbox_notify", outboxNotify && mode.UsesOutbox(pipelineMode)), zap.Bool("operator_token", operatorToken != ""))
	return httpx.Serve(ctx, srv, shutdownTimeout, log)
}
