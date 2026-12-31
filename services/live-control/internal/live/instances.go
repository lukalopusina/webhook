package live

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/mode"
)

const (
	ActionStart = "start"
	ActionStop  = "stop"
	ActionCrash = "crash"
)

// switchable is the allow-list: the only services whose containers the page
// may start, stop, or crash.
var switchable = map[string]bool{
	"commerce-api":       true,
	"outbox-relay":       true,
	"webhook-dispatcher": true,
	"delivery-worker":    true,
	"nats":               true,
}

// ServicesOf lists the services of a pipeline mode in the order of the data
// flow. Containers of other stages can still exist, stopped; they are neither
// shown nor switched.
func ServicesOf(pipelineMode string) []string {
	s := []string{"commerce-api", "postgres"}
	if mode.UsesOutbox(pipelineMode) {
		s = append(s, "outbox-relay")
	}
	if mode.UsesBroker(pipelineMode) {
		s = append(s, "nats", "webhook-dispatcher")
	}
	if mode.UsesJobs(pipelineMode) {
		s = append(s, "delivery-worker")
	}
	return s
}

// Engine is the part of the Docker API that Instances uses.
type Engine interface {
	List(ctx context.Context) ([]Container, error)
	Start(ctx context.Context, containerID string) error
	Stop(ctx context.Context, containerID string) error
	Kill(ctx context.Context, containerID string) error
}

// Instance is one instance of a service as shown on the page.
type Instance struct {
	ID      string `json:"id"` // <service>-<number>
	Service string `json:"service"`
	Number  int    `json:"number"`
	// State is running, starting, unhealthy, stopping, stopped, or crashed.
	State      string `json:"state"`
	Switchable bool   `json:"switchable"`
	// Rate is requests, events, or delivery attempts per second from the
	// service's metrics; nil when no metrics are available.
	Rate *float64 `json:"rate"`
	// Slots maps merchant ID to the jobs this worker holds under a lease.
	// After a crash they stay here until the lease expires.
	Slots map[string]int `json:"slots,omitempty"`

	host string
}

// Instances lists and switches the project's containers.
type Instances struct {
	engine   Engine
	services []string // shown, in this order
	log      *zap.Logger

	mu       sync.Mutex
	stopping map[string]bool // by container ID
}

func NewInstances(engine Engine, services []string, log *zap.Logger) *Instances {
	return &Instances{engine: engine, services: services, log: log, stopping: map[string]bool{}}
}

func (in *Instances) List(ctx context.Context) ([]Instance, error) {
	cs, err := in.engine.List(ctx)
	if err != nil {
		return nil, err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	out := []Instance{}
	for _, c := range cs {
		if !slices.Contains(in.services, c.Service) {
			continue
		}
		out = append(out, Instance{
			ID: c.Service + "-" + strconv.Itoa(c.Number), Service: c.Service, Number: c.Number,
			State: state(c, in.stopping[c.ID]), Switchable: switchable[c.Service],
			host: c.ID[:min(12, len(c.ID))],
		})
	}
	slices.SortFunc(out, func(a, b Instance) int {
		return cmp.Or(cmp.Compare(slices.Index(in.services, a.Service), slices.Index(in.services, b.Service)), cmp.Compare(a.Number, b.Number))
	})
	return out, nil
}

func state(c Container, stopping bool) string {
	switch {
	case c.State == "running" && stopping:
		return "stopping"
	case c.State == "running" && strings.Contains(c.Status, "(health: starting)"):
		return "starting"
	case c.State == "running" && strings.Contains(c.Status, "(unhealthy)"):
		return "unhealthy"
	case c.State == "running":
		return "running"
	case c.State == "restarting":
		return "starting"
	case strings.HasPrefix(c.Status, "Exited (137)"): // SIGKILL
		return "crashed"
	default:
		return "stopped"
	}
}

// Act starts, stops, or crashes one instance. A graceful stop can take up to
// the service's grace period, so it continues in the background.
func (in *Instances) Act(ctx context.Context, id, action string) error {
	c, err := in.find(ctx, id)
	if err != nil {
		return err
	}
	in.log.Info("instance action", zap.String("instance", id), zap.String("action", action))
	switch action {
	case ActionStart:
		return in.engine.Start(ctx, c.ID)
	case ActionCrash:
		if c.State != "running" {
			return httpx.NewError(http.StatusConflict, "not_running", "%s is not running", id)
		}
		return in.engine.Kill(ctx, c.ID)
	case ActionStop:
		in.setStopping(c.ID, true)
		go func() {
			defer in.setStopping(c.ID, false)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := in.engine.Stop(ctx, c.ID); err != nil {
				in.log.Error("stop instance", zap.String("instance", id), zap.Error(err))
			}
		}()
		return nil
	default:
		return httpx.NewError(http.StatusNotFound, "unknown_action", "unknown action %q", action)
	}
}

// find resolves <service>-<number> to a container of the project, only for
// services on the allow-list.
func (in *Instances) find(ctx context.Context, id string) (Container, error) {
	notFound := httpx.NewError(http.StatusNotFound, "unknown_instance", "no switchable instance %q", id)
	i := strings.LastIndexByte(id, '-')
	if i < 0 || !switchable[id[:i]] || !slices.Contains(in.services, id[:i]) {
		return Container{}, notFound
	}
	n, err := strconv.Atoi(id[i+1:])
	if err != nil {
		return Container{}, notFound
	}
	cs, err := in.engine.List(ctx)
	if err != nil {
		return Container{}, err
	}
	for _, c := range cs {
		if c.Service == id[:i] && c.Number == n {
			return c, nil
		}
	}
	return Container{}, notFound
}

func (in *Instances) setStopping(containerID string, v bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if v {
		in.stopping[containerID] = true
	} else {
		delete(in.stopping, containerID)
	}
}
