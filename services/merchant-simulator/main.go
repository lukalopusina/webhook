// Command merchant-simulator runs synthetic merchant webhook receivers with
// configurable latency, failures, rate limits, and timeouts.
package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/env"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/telemetry"
	"github.com/lukalopusina/webhook-platform/services/merchant-simulator/internal/simulator"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "merchant-simulator:", err)
		os.Exit(1)
	}
}

func run() error {
	var l env.Loader
	var (
		addr        = l.String("HTTP_ADDR", ":8090")
		historySize = l.Int("SIMULATOR_HISTORY", 1000)
		stateFile   = l.String("SIMULATOR_STATE_FILE", "")
		receipts    = l.String("SIMULATOR_RECEIPTS_FILE", "")
		logLevel    = l.String("LOG_LEVEL", "info")
	)
	l.Check(historySize >= 0, "SIMULATOR_HISTORY must be >= 0")
	if err := l.Err(); err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log, err := logging.New("merchant-simulator", logLevel)
	if err != nil {
		return err
	}
	defer func() { _ = log.Sync() }()
	flushTelemetry, err := telemetry.Setup(context.Background(), "merchant-simulator", log)
	if err != nil {
		return err
	}
	defer flushTelemetry()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sim := simulator.New(historySize)
	if stateFile != "" {
		n, err := sim.LoadState(stateFile)
		if err != nil {
			return err
		}
		log.Info("loaded receiver configs", zap.String("file", stateFile), zap.Int("receivers", n))
	}
	if receipts != "" {
		if err := sim.OpenReceipts(receipts); err != nil {
			return err
		}
		defer func() {
			if err := sim.CloseReceipts(); err != nil {
				log.Error("close receipt log", zap.Error(err))
			}
		}()
		go flushReceipts(ctx, sim, log)
		log.Info("appending receipts", zap.String("file", receipts))
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           (&simulator.Handler{Sim: sim, Log: log}).Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		// Hanging receivers must be able to cut connections on shutdown.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	return httpx.Serve(ctx, srv, 5*time.Second, log)
}

func flushReceipts(ctx context.Context, sim *simulator.Simulator, log *zap.Logger) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := sim.FlushReceipts(); err != nil {
				log.Error("flush receipt log", zap.Error(err))
				return
			}
		}
	}
}
