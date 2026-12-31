package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/lukalopusina/webhook-platform/platform/httpx"
)

const (
	MaxOrdersPerSecond = 200
	MaxBurst           = 2000
	maxShare           = 10

	senders      = 64
	tick         = 20 * time.Millisecond
	rateWindow   = 5 // seconds
	defaultRate  = 5
	defaultShare = 1
	// The generator pauses when no page has asked for the state for this
	// long, so a forgotten `make live` does not fill the database. Browsers
	// slow the timers of background tabs down to one call per minute.
	watchTimeout = 90 * time.Second

	keptResponses  = 3000
	responseWindow = 10 * time.Second // of the 95th percentile
)

// The steps of an order after its creation. Every step is one business event.
var (
	shortOrder = []string{"pay"}
	fullOrder  = []string{"pay", "ship", "deliver"}
)

// SendOrder creates one order and takes it through steps. It returns one call
// for every request it made; only the last one can have failed.
type SendOrder func(ctx context.Context, merchantID string, steps []string) []Call

// Call is one answered or failed request to the API.
type Call struct {
	Duration time.Duration
	Err      error
}

// Response is one request to the API, for the response times on the page.
type Response struct {
	At         int64   `json:"t"` // Unix milliseconds, when the answer arrived
	MerchantID string  `json:"merchant_id"`
	DurationMS float64 `json:"ms"`
	OK         bool    `json:"ok"`
}

// Load is the state of the order generator.
type Load struct {
	OrdersPerSecond float64            `json:"orders_per_second"`
	Paused          bool               `json:"paused"`
	Shares          map[string]float64 `json:"shares"` // by merchant ID
	BurstLeft       int                `json:"burst_left"`
	// FullOrders also ships and delivers every order: four events, not two.
	FullOrders bool `json:"full_orders"`
	// Measured over the last few seconds.
	EventRate     float64  `json:"event_rate"`
	ErrorRate     float64  `json:"error_rate"`
	ResponseP95MS *float64 `json:"response_p95_ms"` // nil without requests
	// Totals since the service started.
	Orders    int64  `json:"orders"`
	Errors    int64  `json:"errors"`
	Skipped   int64  `json:"skipped"` // not sent: all senders were busy
	LastError string `json:"last_error,omitempty"`
}

// LoadPatch changes the fields that are set.
type LoadPatch struct {
	OrdersPerSecond *float64           `json:"orders_per_second"`
	Paused          *bool              `json:"paused"`
	Shares          map[string]float64 `json:"shares"`
	Burst           *int               `json:"burst"`
	FullOrders      *bool              `json:"full_orders"`
}

// Generator creates orders at a fixed rate, independent of how fast the API
// answers, and spreads them over the merchants by share.
type Generator struct {
	send SendOrder
	jobs chan string
	now  func() time.Time

	mu        sync.Mutex
	load      Load
	merchants []string
	events    counter
	errors    counter
	responses []Response // newest last
	watchedAt time.Time
}

func NewGenerator(send SendOrder, paused bool) *Generator {
	return &Generator{
		send: send, jobs: make(chan string, senders), now: time.Now,
		load: Load{OrdersPerSecond: defaultRate, Paused: paused, Shares: map[string]float64{}},
	}
}

// Watch records that a page is open.
func (g *Generator) Watch() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.watchedAt = g.now()
}

func (g *Generator) Watched() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.now().Sub(g.watchedAt) < watchTimeout
}

// SetMerchants sets who receives orders. New merchants get the default share.
func (g *Generator) SetMerchants(ids []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.merchants = slices.Clone(ids)
	for _, id := range ids {
		if _, ok := g.load.Shares[id]; !ok {
			g.load.Shares[id] = defaultShare
		}
	}
}

func (g *Generator) Apply(p LoadPatch) error {
	invalid := func(format string, args ...any) error {
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_load", format, args...)
	}
	if r := p.OrdersPerSecond; r != nil && (math.IsNaN(*r) || *r < 0 || *r > MaxOrdersPerSecond) {
		return invalid("orders_per_second must be between 0 and %d", MaxOrdersPerSecond)
	}
	if b := p.Burst; b != nil && (*b < 1 || *b > MaxBurst) {
		return invalid("burst must be between 1 and %d", MaxBurst)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, s := range p.Shares {
		if !slices.Contains(g.merchants, id) {
			return invalid("unknown merchant %q", id)
		}
		if math.IsNaN(s) || s < 0 || s > maxShare {
			return invalid("a share must be between 0 and %d", maxShare)
		}
	}
	if p.OrdersPerSecond != nil {
		g.load.OrdersPerSecond = *p.OrdersPerSecond
	}
	if p.Paused != nil {
		g.load.Paused = *p.Paused
	}
	if p.FullOrders != nil {
		g.load.FullOrders = *p.FullOrders
	}
	for id, s := range p.Shares {
		g.load.Shares[id] = s
	}
	if p.Burst != nil {
		g.load.BurstLeft = min(g.load.BurstLeft+*p.Burst, MaxBurst)
	}
	return nil
}

func (g *Generator) Snapshot() Load {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.load
	l.Shares = map[string]float64{}
	for _, id := range g.merchants {
		l.Shares[id] = g.load.Shares[id]
	}
	now := g.now()
	l.EventRate, l.ErrorRate = g.events.rate(now), g.errors.rate(now)
	l.ResponseP95MS = g.responseP95(now)
	return l
}

func (g *Generator) responseP95(now time.Time) *float64 {
	from := now.Add(-responseWindow).UnixMilli()
	var ms []float64
	for _, r := range slices.Backward(g.responses) {
		if r.At < from {
			break
		}
		ms = append(ms, r.DurationMS)
	}
	if len(ms) == 0 {
		return nil
	}
	slices.Sort(ms)
	return &ms[int(math.Ceil(0.95*float64(len(ms))))-1]
}

// Responses returns the latest requests, oldest first.
func (g *Generator) Responses() []Response {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Response{}, g.responses...)
}

func (g *Generator) steps() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.load.FullOrders {
		return fullOrder
	}
	return shortOrder
}

// Run sends orders until ctx is cancelled.
func (g *Generator) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	for range senders {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case id := <-g.jobs:
					g.record(id, g.send(ctx, id, g.steps()))
				}
			}
		})
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	var due float64
	last := g.now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			now := g.now()
			due = g.step(due, now.Sub(last))
			last = now
		}
	}
}

// step hands the orders due after elapsed to the senders and returns the
// remaining fraction of an order.
func (g *Generator) step(due float64, elapsed time.Duration) float64 {
	watched := g.Watched()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.load.Paused || !watched {
		return 0
	}
	for due += g.load.OrdersPerSecond * elapsed.Seconds(); due >= 1; due-- {
		id, ok := g.pick(rand.Float64())
		switch {
		case !ok || g.enqueue(id):
		case g.load.BurstLeft > 0: // the burst fills the senders; go out with it
			g.load.BurstLeft++
		default:
			g.load.Skipped++
		}
	}
	// A burst goes out as fast as the senders accept it.
	for g.load.BurstLeft > 0 {
		id, ok := g.pick(rand.Float64())
		if !ok || !g.enqueue(id) {
			break
		}
		g.load.BurstLeft--
	}
	return due
}

func (g *Generator) enqueue(id string) bool {
	select {
	case g.jobs <- id:
		return true
	default:
		return false
	}
}

// pick returns the merchant at position r (0 <= r < 1) of the summed shares.
func (g *Generator) pick(r float64) (string, bool) {
	var total float64
	for _, id := range g.merchants {
		total += g.load.Shares[id]
	}
	r *= total
	for _, id := range g.merchants {
		if s := g.load.Shares[id]; r < s {
			return id, true
		} else {
			r -= s
		}
	}
	return "", false
}

func (g *Generator) record(merchantID string, calls []Call) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for i, c := range calls {
		if c.Err == nil {
			g.events.add(now, 1)
			if i == 0 {
				g.load.Orders++
			}
		} else {
			g.errors.add(now, 1)
			g.load.Errors++
			g.load.LastError = c.Err.Error()
		}
		g.responses = append(g.responses, Response{
			At: now.UnixMilli(), MerchantID: merchantID,
			DurationMS: float64(c.Duration.Microseconds()) / 1000, OK: c.Err == nil,
		})
	}
	g.responses = g.responses[max(0, len(g.responses)-keptResponses):]
}

// counter counts per second to give a rate over the last rateWindow seconds.
type counter struct {
	seconds [rateWindow + 1]int64
	counts  [rateWindow + 1]int
}

func (c *counter) add(now time.Time, n int) {
	s := now.Unix()
	i := s % int64(len(c.seconds))
	if c.seconds[i] != s {
		c.seconds[i], c.counts[i] = s, 0
	}
	c.counts[i] += n
}

// rate leaves out the current, incomplete second.
func (c *counter) rate(now time.Time) float64 {
	var sum int
	for i, s := range c.seconds {
		if age := now.Unix() - s; age >= 1 && age <= rateWindow {
			sum += c.counts[i]
		}
	}
	return float64(sum) / rateWindow
}

// OrderAPI sends orders to the commerce API. A failed request is not
// repeated, because the API may have created the order before it failed.
func OrderAPI(baseURL, token string) SendOrder {
	client := &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: senders},
	}
	post := func(ctx context.Context, path string, in, out any) error {
		body, err := json.Marshal(in)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return err
		}
		if resp.StatusCode >= 300 {
			return fmt.Errorf("the order API answered %s", resp.Status)
		}
		return json.Unmarshal(b, out)
	}
	return func(ctx context.Context, merchantID string, steps []string) (calls []Call) {
		var created struct {
			Order struct {
				ID string `json:"id"`
			} `json:"order"`
		}
		call := func(path string, in, out any) bool {
			start := time.Now()
			err := post(ctx, path, in, out)
			calls = append(calls, Call{Duration: time.Since(start), Err: err})
			return err == nil
		}
		orders := "/v1/merchants/" + merchantID + "/orders"
		if !call(orders, map[string]any{"amount_cents": 1000 + rand.IntN(20000), "currency": "EUR"}, &created) {
			return calls
		}
		for _, step := range steps {
			if !call(orders+"/"+created.Order.ID+"/"+step, struct{}{}, &struct{}{}) {
				return calls
			}
		}
		return calls
	}
}
