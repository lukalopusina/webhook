// Package live collects the state of the running stage for the web page,
// generates its orders, and switches its instances.
package live

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/mode"
)

const (
	refreshEvery  = time.Second
	sourceTimeout = 3 * time.Second
	historyPoints = 120
	maxMerchants  = 12
	// Metrics are exported every two seconds; the window covers several exports.
	metricsWindow = "15s"
	// LivePrefix marks the simulated servers of merchants added on the page.
	LivePrefix = "live-"
)

// seedMerchants are the merchants of `make seed`.
var seedMerchants = []string{"Acme Outdoor", "Legacy Furniture", "Flaky Gadgets", "Offline Books"}

type Settings struct {
	Stage             string  `json:"stage"` // file name in deploy/stages, empty when unknown
	PipelineMode      string  `json:"pipeline_mode"`
	LoadBalancer      bool    `json:"load_balancer"` // in front of several API instances
	WorkerConcurrency int     `json:"worker_concurrency"`
	WorkerLeaseS      float64 `json:"worker_lease_s"`
	IsolationMode     string  `json:"isolation_mode"`
}

// State is everything the page shows. A nil value means that its source did
// not answer; Problems then says why.
type State struct {
	At        time.Time         `json:"at"`
	Since     time.Time         `json:"since"`
	Settings  Settings          `json:"settings"`
	Load      Load              `json:"load"`
	Instances []Instance        `json:"instances"`
	Queues    Queues            `json:"queues"`
	Merchants []Merchant        `json:"merchants"`
	Totals    *Totals           `json:"totals"`
	History   []Point           `json:"history"`
	Problems  map[string]string `json:"problems"`
}

type Queues struct {
	// Nil also when the stage does not have the queue.
	Outbox *int64 `json:"outbox"` // committed, not yet published
	// NATS holds events not yet handed to a dispatcher; NATSUnacked are with
	// a dispatcher that has not confirmed them.
	NATS        *int64 `json:"nats"`
	NATSUnacked *int64 `json:"nats_unacked"`
	Due         *int64 `json:"due"`     // jobs waiting for a free worker slot
	Waiting     *int64 `json:"waiting"` // jobs waiting for their retry time
	// Being sent. Without jobs these are the deliveries recorded since this
	// service started that have no result; a crash leaves them so for good.
	InProgress *int64 `json:"in_progress"`
	// Not queues: the events the inbox remembers and how many repeated copies
	// of them it recognised. Both shrink when old rows are deleted.
	Inbox           *int64 `json:"inbox"`
	InboxDuplicates *int64 `json:"inbox_duplicates"`
}

type Merchant struct {
	ID          string   `db:"id" json:"id"`
	Name        string   `db:"name" json:"name"`
	EndpointIDs []string `db:"-" json:"endpoint_ids"`
	Enabled     bool     `db:"enabled" json:"enabled"`
	Receiver    string   `db:"-" json:"receiver"`
	Due         int64    `db:"-" json:"due"`
	Waiting     int64    `db:"-" json:"waiting"`
	InProgress  int64    `db:"-" json:"in_progress"`
	// Over the last few seconds: finished deliveries and the average time
	// from the creation of the job to its delivery.
	DeliveredRate float64  `db:"-" json:"delivered_rate"`
	GivenUpRate   float64  `db:"-" json:"given_up_rate"`
	DeliveryTimeS *float64 `db:"-" json:"delivery_time_s"`
	// From the simulated server; nil when it did not answer.
	Server *MerchantServer `db:"-" json:"server"`

	URL         string `db:"url" json:"-"`
	EndpointCSV string `db:"endpoints" json:"-"`
}

type MerchantServer struct {
	Profile      string  `json:"profile"`
	LatencyMinMS int     `json:"latency_min_ms"`
	LatencyMaxMS int     `json:"latency_max_ms"`
	FailureRate  float64 `json:"failure_rate"`
	RateLimit    int     `json:"rate_limit_per_second"`
	Hang         bool    `json:"hang"`
	BadSignature int64   `json:"invalid_signatures"`
	Requests     int64   `json:"requests"`
	Rejected     int64   `json:"rejected"` // including rate-limited requests
	Duplicates   int64   `json:"duplicates"`
	RequestRate  float64 `json:"request_rate"`
	RejectedRate float64 `json:"rejected_rate"`
}

// Totals cover the shown merchants since this service started.
type Totals struct {
	Committed int64 `db:"committed" json:"committed"`
	Recorded  int64 `db:"recorded" json:"recorded"`
}

// Point is one second of queue history.
type Point struct {
	At         int64   `json:"t"` // Unix seconds
	Outbox     *int64  `json:"outbox"`
	NATS       *int64  `json:"nats"`
	Due        *int64  `json:"due"`
	Waiting    *int64  `json:"waiting"`
	EventRate  float64 `json:"event_rate"`
	Deliveries float64 `json:"delivery_rate"`

	ResponseP95MS *float64 `json:"response_p95_ms"`
}

type Collector struct {
	DB           *sqlx.DB
	Instances    *Instances
	Generator    *Generator
	SimulatorURL string
	NATSURL      string
	MetricsURL   string
	Settings     Settings
	Log          *zap.Logger

	since   time.Time
	samples []serverSample // newest last, for request rates

	mu    sync.Mutex
	state State
}

type serverSample struct {
	at       time.Time
	requests map[string]int64
	rejected map[string]int64
}

// Run refreshes the state once and then every second while a page is open.
func (c *Collector) Run(ctx context.Context) {
	c.since = time.Now()
	c.refresh(ctx)
	t := time.NewTicker(refreshEvery)
	defer t.Stop()
	for {
		if c.Generator.Watched() {
			c.refresh(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// State returns the latest state with the current generator settings, so a
// changed control is visible at once.
func (c *Collector) State() State {
	c.mu.Lock()
	s := c.state
	c.mu.Unlock()
	if s.Instances == nil { // asked before the first refresh finished
		s = c.empty()
	}
	s.Load = c.Generator.Snapshot()
	return s
}

func (c *Collector) empty() State {
	return State{
		At: time.Now(), Since: c.since, Settings: c.Settings, Instances: []Instance{}, Merchants: []Merchant{},
		History: []Point{}, Problems: map[string]string{},
	}
}

// refresh asks every source in parallel. A source that does not answer
// leaves its part empty and does not hold up the others for long.
func (c *Collector) refresh(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	next := c.empty()
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		slots     map[string]map[string]int
		rates     map[string]float64
		receivers map[string]receiverView
	)
	source := func(name string, fn func() error) {
		wg.Go(func() {
			if err := fn(); err != nil {
				mu.Lock()
				defer mu.Unlock()
				next.Problems[name] = err.Error()
			}
		})
	}
	source("docker", func() error {
		list, err := c.Instances.List(ctx)
		if err == nil {
			next.Instances = list
		}
		return err
	})
	if mode.UsesBroker(c.Settings.PipelineMode) {
		source("nats", func() (err error) {
			next.Queues.NATS, next.Queues.NATSUnacked, err = c.natsBacklog(ctx)
			return err
		})
	}
	source("metrics", func() (err error) { rates, err = c.instanceRates(ctx); return err })
	source("simulator", func() (err error) { receivers, err = c.receivers(ctx); return err })
	source("database", func() (err error) {
		if next.Merchants, err = c.merchants(ctx); err != nil {
			next.Merchants = []Merchant{}
			return err
		}
		if err := c.jobs(ctx, &next); err != nil {
			return err
		}
		if mode.UsesJobs(c.Settings.PipelineMode) {
			slots, err = c.slots(ctx)
		}
		return err
	})
	wg.Wait()

	for i := range next.Instances {
		in := &next.Instances[i]
		if in.State != "stopped" && in.State != "crashed" {
			if r, ok := rates[in.host]; ok {
				in.Rate = &r
			}
		}
		in.Slots = slots[in.host]
	}
	c.addServers(&next, receivers)
	if _, failed := next.Problems["database"]; !failed {
		ids := make([]string, len(next.Merchants))
		for i, m := range next.Merchants {
			ids[i] = m.ID
		}
		c.Generator.SetMerchants(ids)
	}
	load := c.Generator.Snapshot()
	p := Point{
		At: next.At.Unix(), Outbox: next.Queues.Outbox, NATS: next.Queues.NATS,
		Due: next.Queues.Due, Waiting: next.Queues.Waiting, EventRate: load.EventRate, ResponseP95MS: load.ResponseP95MS,
	}
	for _, m := range next.Merchants {
		p.Deliveries += m.DeliveredRate
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	h := append(c.state.History[:len(c.state.History):len(c.state.History)], p)
	next.History = h[max(0, len(h)-historyPoints):]
	for name, problem := range next.Problems {
		if c.state.Problems[name] == "" {
			c.Log.Warn("source unavailable", zap.String("source", name), zap.String("error", problem))
		}
	}
	c.state = next
}

// merchants returns the seed merchants and those added on the page, not the
// merchants of earlier experiments in the same database.
func (c *Collector) merchants(ctx context.Context) ([]Merchant, error) {
	ms := []Merchant{}
	q, args, err := sqlx.In(`
		SELECT m.id, m.name, bool_or(e.enabled) AS enabled,
		       string_agg(e.id, ',' ORDER BY e.created_at, e.id) AS endpoints,
		       (array_agg(e.url ORDER BY e.created_at, e.id))[1] AS url
		FROM commerce.merchants m JOIN webhooks.endpoints e ON e.merchant_id = m.id
		WHERE m.name IN (?) OR e.url LIKE ?
		GROUP BY m.id ORDER BY m.created_at, m.id LIMIT ?`,
		seedMerchants, "%/hooks/"+LivePrefix+"%", maxMerchants)
	if err != nil {
		return nil, err
	}
	if err := c.DB.SelectContext(ctx, &ms, c.DB.Rebind(q), args...); err != nil {
		return nil, fmt.Errorf("merchants: %w", err)
	}
	for i := range ms {
		ms[i].EndpointIDs = strings.Split(ms[i].EndpointCSV, ",")
		ms[i].Receiver = ms[i].URL[strings.LastIndexByte(ms[i].URL, '/')+1:]
	}
	return ms, nil
}

// jobs fills the queue sizes, the figures per merchant, and the totals.
func (c *Collector) jobs(ctx context.Context, s *State) error {
	byID := map[string]*Merchant{}
	ids := make([]string, len(s.Merchants))
	for i := range s.Merchants {
		ids[i] = s.Merchants[i].ID
		byID[ids[i]] = &s.Merchants[i]
	}

	if mode.UsesOutbox(c.Settings.PipelineMode) {
		var outbox int64
		if err := c.DB.GetContext(ctx, &outbox, `SELECT count(*) FROM commerce.outbox WHERE published_at IS NULL`); err != nil {
			return fmt.Errorf("outbox: %w", err)
		}
		s.Queues.Outbox = &outbox
	}
	if mode.UsesInbox(c.Settings.PipelineMode) {
		var inbox struct {
			Events     int64 `db:"events"`
			Duplicates int64 `db:"duplicates"`
		}
		if err := c.DB.GetContext(ctx, &inbox, `
			SELECT count(*) AS events, COALESCE(sum(duplicates), 0)::bigint AS duplicates
			FROM webhooks.inbox WHERE consumer = $1`, broker.Consumer); err != nil {
			return fmt.Errorf("inbox: %w", err)
		}
		s.Queues.Inbox, s.Queues.InboxDuplicates = &inbox.Events, &inbox.Duplicates
	}

	// A job whose lease expired is due again, whoever held it.
	query, args := `
		SELECT merchant_id,
		       count(*) FILTER (WHERE next_attempt_at <= now()) AS due,
		       count(*) FILTER (WHERE next_attempt_at > now() AND lease_owner IS NULL) AS waiting,
		       count(*) FILTER (WHERE next_attempt_at > now() AND lease_owner IS NOT NULL) AS in_progress
		FROM webhooks.deliveries
		WHERE status IN ('pending', 'retrying') AND next_attempt_at IS NOT NULL
		GROUP BY merchant_id`, []any{}
	usesJobs := mode.UsesJobs(c.Settings.PipelineMode)
	if !usesJobs {
		query, args = `
			SELECT merchant_id, 0 AS due, 0 AS waiting, count(*) AS in_progress
			FROM webhooks.deliveries
			WHERE status = 'pending' AND created_at >= $1
			GROUP BY merchant_id`, []any{c.since}
	}
	var open []struct {
		MerchantID string `db:"merchant_id"`
		Due        int64  `db:"due"`
		Waiting    int64  `db:"waiting"`
		InProgress int64  `db:"in_progress"`
	}
	if err := c.DB.SelectContext(ctx, &open, query, args...); err != nil {
		return fmt.Errorf("open jobs: %w", err)
	}
	var due, waiting, inProgress int64
	for _, o := range open {
		due, waiting, inProgress = due+o.Due, waiting+o.Waiting, inProgress+o.InProgress
		if m := byID[o.MerchantID]; m != nil {
			m.Due, m.Waiting, m.InProgress = o.Due, o.Waiting, o.InProgress
		}
	}
	s.Queues.InProgress = &inProgress
	if usesJobs {
		s.Queues.Due, s.Queues.Waiting = &due, &waiting
	}

	var done []struct {
		MerchantID string   `db:"merchant_id"`
		Succeeded  int64    `db:"succeeded"`
		Failed     int64    `db:"failed"`
		TimeS      *float64 `db:"time_s"`
	}
	if err := c.DB.SelectContext(ctx, &done, `
		SELECT merchant_id, count(*) FILTER (WHERE status = 'succeeded') AS succeeded,
		       count(*) FILTER (WHERE status = 'failed') AS failed,
		       (avg(extract(epoch FROM completed_at - created_at)) FILTER (WHERE status = 'succeeded'))::float8 AS time_s
		FROM webhooks.deliveries
		WHERE completed_at IS NOT NULL AND completed_at >= now() - make_interval(secs => $1)
		GROUP BY merchant_id`, rateWindow); err != nil {
		return fmt.Errorf("finished jobs: %w", err)
	}
	for _, d := range done {
		if m := byID[d.MerchantID]; m != nil {
			m.DeliveredRate = float64(d.Succeeded) / rateWindow
			m.GivenUpRate = float64(d.Failed) / rateWindow
			m.DeliveryTimeS = d.TimeS
		}
	}

	if len(ids) == 0 {
		return nil
	}
	// Every version of an order is one committed event.
	q, args, err := sqlx.In(`
		SELECT (SELECT COALESCE(sum(version), 0) FROM commerce.orders WHERE merchant_id IN (?) AND created_at >= ?) AS committed,
		       (SELECT count(*) FROM webhooks.events WHERE merchant_id IN (?) AND occurred_at >= ?) AS recorded`,
		ids, c.since, ids, c.since)
	if err != nil {
		return err
	}
	var t Totals
	if err := c.DB.GetContext(ctx, &t, c.DB.Rebind(q), args...); err != nil {
		return fmt.Errorf("totals: %w", err)
	}
	s.Totals = &t
	return nil
}

// slots returns the leased jobs by worker host name and merchant.
func (c *Collector) slots(ctx context.Context) (map[string]map[string]int, error) {
	var rows []struct {
		Owner      string `db:"lease_owner"`
		MerchantID string `db:"merchant_id"`
		N          int    `db:"n"`
	}
	if err := c.DB.SelectContext(ctx, &rows, `
		SELECT lease_owner, merchant_id, count(*) AS n FROM webhooks.deliveries
		WHERE status IN ('pending', 'retrying') AND next_attempt_at > now() AND lease_owner IS NOT NULL
		GROUP BY lease_owner, merchant_id`); err != nil {
		return nil, fmt.Errorf("worker slots: %w", err)
	}
	out := map[string]map[string]int{}
	for _, r := range rows {
		host := ownerHost(r.Owner)
		if out[host] == nil {
			out[host] = map[string]int{}
		}
		out[host][r.MerchantID] += r.N
	}
	return out, nil
}

// ownerHost returns the host name in a lease owner (<host>/<worker ID>). In
// Docker it is the short container ID.
func ownerHost(owner string) string {
	host, _, _ := strings.Cut(owner, "/")
	return host
}

func (c *Collector) natsBacklog(ctx context.Context) (pending, unacked *int64, err error) {
	var body struct {
		Accounts []struct {
			Streams []struct {
				Name      string `json:"name"`
				Consumers []struct {
					Name       string `json:"name"`
					Pending    int64  `json:"num_pending"`
					AckPending int64  `json:"num_ack_pending"`
				} `json:"consumer_detail"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := getJSON(ctx, c.NATSURL+"/jsz?consumers=true", &body); err != nil {
		return nil, nil, err
	}
	for _, a := range body.Accounts {
		for _, s := range a.Streams {
			for _, con := range s.Consumers {
				if s.Name == broker.Stream && con.Name == broker.Consumer {
					return &con.Pending, &con.AckPending, nil
				}
			}
		}
	}
	return nil, nil, fmt.Errorf("consumer %s not found", broker.Consumer)
}

// instanceRates returns the work per second by container: order requests of
// the API, events of relay and dispatcher, attempts of the workers. Other API
// requests, such as those of the page, write no events and do not count.
func (c *Collector) instanceRates(ctx context.Context) (map[string]float64, error) {
	metrics := []string{"webhook_outbox_published_total", "webhook_dispatcher_messages_total"}
	if mode.UsesJobs(c.Settings.PipelineMode) { // else the API or the dispatcher makes the attempts
		metrics = append(metrics, "webhook_delivery_attempts_total")
	}
	query := `sum by (service_instance_id) (rate({__name__=~"` + strings.Join(metrics, "|") + `"}[` + metricsWindow + `]) or rate(http_server_request_duration_seconds_count{` +
		`http_request_method="POST",http_route=~"/v1/merchants/:merchantID/orders.*"}[` + metricsWindow + `]))`
	var body struct {
		Data struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := getJSON(ctx, c.MetricsURL+"/api/v1/query?query="+url.QueryEscape(query), &body); err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, r := range body.Data.Result {
		s, _ := r.Value[1].(string)
		if v, err := strconv.ParseFloat(s, 64); err == nil {
			out[r.Metric["service_instance_id"]] = v
		}
	}
	return out, nil
}

type receiverView struct {
	Name   string `json:"name"`
	Config struct {
		Profile      string  `json:"profile"`
		LatencyMinMS int     `json:"latency_min_ms"`
		LatencyMaxMS int     `json:"latency_max_ms"`
		FailureRate  float64 `json:"failure_rate"`
		RateLimit    int     `json:"rate_limit_per_second"`
		Hang         bool    `json:"hang"`
	} `json:"config"`
	Stats struct {
		Requests    int64 `json:"requests"`
		Rejected    int64 `json:"rejected"`
		RateLimited int64 `json:"rate_limited"`
		Duplicates  int64 `json:"duplicates"`

		InvalidSignatures int64 `json:"invalid_signatures"`
	} `json:"stats"`
}

func (c *Collector) receivers(ctx context.Context) (map[string]receiverView, error) {
	var body struct {
		Data []receiverView `json:"data"`
	}
	if err := getJSON(ctx, c.SimulatorURL+"/control/receivers", &body); err != nil {
		return nil, err
	}
	out := make(map[string]receiverView, len(body.Data))
	for _, r := range body.Data {
		out[r.Name] = r
	}
	return out, nil
}

// addServers adds the simulated servers and their request rates, computed
// from the oldest sample of the last rateWindow seconds.
func (c *Collector) addServers(s *State, receivers map[string]receiverView) {
	if receivers == nil {
		return
	}
	sample := serverSample{at: s.At, requests: map[string]int64{}, rejected: map[string]int64{}}
	for name, r := range receivers {
		sample.requests[name], sample.rejected[name] = r.Stats.Requests, r.Stats.Rejected+r.Stats.RateLimited
	}
	c.samples = append(c.samples, sample)
	for len(c.samples) > 1 && sample.at.Sub(c.samples[0].at) > (rateWindow+1)*time.Second {
		c.samples = c.samples[1:]
	}
	first := c.samples[0]
	perSecond := func(now, before int64) float64 {
		elapsed := sample.at.Sub(first.at).Seconds()
		if elapsed <= 0 || now < before { // now < before: the simulator restarted
			return 0
		}
		return float64(now-before) / elapsed
	}
	for i := range s.Merchants {
		m := &s.Merchants[i]
		r, ok := receivers[m.Receiver]
		if !ok {
			continue
		}
		m.Server = &MerchantServer{
			Profile: r.Config.Profile, LatencyMinMS: r.Config.LatencyMinMS, LatencyMaxMS: r.Config.LatencyMaxMS,
			FailureRate: r.Config.FailureRate, RateLimit: r.Config.RateLimit, Hang: r.Config.Hang,
			Requests: r.Stats.Requests, Rejected: sample.rejected[m.Receiver], Duplicates: r.Stats.Duplicates,
			BadSignature: r.Stats.InvalidSignatures,
			RequestRate:  perSecond(sample.requests[m.Receiver], first.requests[m.Receiver]),
			RejectedRate: perSecond(sample.rejected[m.Receiver], first.rejected[m.Receiver]),
		}
	}
}

func getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", req.URL.Host, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
