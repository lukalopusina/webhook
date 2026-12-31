// Command live-control serves the web page: it reports the state of every
// service and queue of the running stage, generates orders, and starts, stops,
// and crashes instances of this Compose project through the Docker API. It is
// for demonstrations on one computer and exists only in compose.control.yml.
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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/env"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/mode"
	"github.com/lukalopusina/webhook-platform/services/live-control/internal/live"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "live-control:", err)
		os.Exit(1)
	}
}

func run() error {
	var l env.Loader
	var (
		addr         = l.String("HTTP_ADDR", ":8100")
		databaseURL  = l.String("DATABASE_URL", "")
		apiURL       = l.String("API_URL", "")
		apiToken     = l.String("API_TOKEN", "")
		simulatorURL = l.String("SIMULATOR_URL", "")
		natsURL      = l.String("NATS_URL", "")
		monitorURL   = l.String("NATS_MONITOR_URL", "")
		metricsURL   = l.String("METRICS_URL", "")
		dockerSocket = l.String("DOCKER_SOCKET", "/var/run/docker.sock")
		project      = l.String("COMPOSE_PROJECT", "webhook-platform")
		concurrency  = l.Int("WORKER_CONCURRENCY", 32)
		lease        = l.Duration("WORKER_LEASE", 30*time.Second)
		isolation    = l.String("ISOLATION_MODE", "none")
		stage        = l.String("STAGE", "")
		pipelineMode = l.String("PIPELINE_MODE", mode.DurableJobs)
		balancer     = l.Bool("LOAD_BALANCER", false)
		paused       = l.Bool("ORDERS_PAUSED", false)
		logLevel     = l.String("LOG_LEVEL", "info")
	)
	l.Check(databaseURL != "" && apiURL != "" && simulatorURL != "" && natsURL != "" && monitorURL != "" && metricsURL != "",
		"DATABASE_URL, API_URL, SIMULATOR_URL, NATS_URL, NATS_MONITOR_URL and METRICS_URL are required")
	l.Check(mode.Valid(pipelineMode), "PIPELINE_MODE must be one of %v", mode.All)
	if err := l.Err(); err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	log, err := logging.New("live-control", logLevel)
	if err != nil {
		return err
	}
	defer func() { _ = log.Sync() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pg, err := db.Connect(ctx, databaseURL, 4, log)
	if err != nil {
		return err
	}
	defer func() { _ = pg.Close() }()

	samples := &live.Samples{DB: pg, Jobs: mode.UsesJobs(pipelineMode)}
	repeater := &live.Repeater{DB: pg}
	if mode.UsesBroker(pipelineMode) {
		// To read messages and to repeat one. NATS can be stopped from the page,
		// so the connection keeps trying, and a message published meanwhile fails
		// at once instead of waiting in a buffer.
		nc, err := nats.Connect(natsURL, nats.Name("live-control"),
			nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1), nats.ReconnectWait(time.Second),
			nats.ReconnectBufSize(-1))
		if err != nil {
			return fmt.Errorf("connect to nats: %w", err)
		}
		defer nc.Close()
		if samples.JetStream, err = jetstream.New(nc); err != nil {
			return err
		}
		if mode.UsesInbox(pipelineMode) {
			repeater.Publish = live.Publisher(samples.JetStream)
		}
	}

	instances := live.NewInstances(live.NewDocker(dockerSocket, project), live.ServicesOf(pipelineMode), log)
	generator := live.NewGenerator(live.OrderAPI(apiURL, apiToken), paused)
	collector := &live.Collector{
		DB:           pg,
		Instances:    instances,
		Generator:    generator,
		SimulatorURL: simulatorURL,
		NATSURL:      monitorURL,
		MetricsURL:   metricsURL,
		Settings: live.Settings{
			Stage:             stage,
			PipelineMode:      pipelineMode,
			LoadBalancer:      balancer,
			WorkerConcurrency: concurrency,
			WorkerLeaseS:      lease.Seconds(),
			IsolationMode:     isolation,
		},
		Log: log,
	}
	go generator.Run(ctx)
	go collector.Run(ctx)

	e := httpx.New(log)
	httpx.Health(e)
	(&live.Server{
		Collector: collector, Generator: generator, Instances: instances,
		Samples: samples, Repeater: repeater,
	}).Register(e)
	return httpx.Serve(ctx, &http.Server{Addr: addr, Handler: e, ReadHeaderTimeout: 5 * time.Second}, 5*time.Second, log)
}
