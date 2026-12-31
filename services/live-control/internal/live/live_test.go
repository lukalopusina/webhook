package live

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/mode"
)

type fakeEngine struct {
	containers []Container
	calls      chan string
}

func (f *fakeEngine) List(context.Context) ([]Container, error) { return f.containers, nil }
func (f *fakeEngine) Start(_ context.Context, id string) error  { f.calls <- "start " + id; return nil }
func (f *fakeEngine) Stop(_ context.Context, id string) error   { f.calls <- "stop " + id; return nil }
func (f *fakeEngine) Kill(_ context.Context, id string) error   { f.calls <- "kill " + id; return nil }

func newFake() *fakeEngine {
	return &fakeEngine{calls: make(chan string, 10), containers: []Container{
		{ID: "w2", Service: "delivery-worker", Number: 2, State: "exited", Status: "Exited (137) 1 second ago"},
		{ID: "w1", Service: "delivery-worker", Number: 1, State: "running", Status: "Up 1 minute (healthy)"},
		{ID: "a1", Service: "commerce-api", Number: 1, State: "running", Status: "Up 1 second (health: starting)"},
		{ID: "pg", Service: "postgres", Number: 1, State: "running", Status: "Up 1 minute (healthy)"},
		{ID: "lc", Service: "live-control", Number: 1, State: "running", Status: "Up 1 minute (healthy)"},
		{ID: "gf", Service: "grafana", Number: 1, State: "running", Status: "Up 1 minute"},
	}}
}

func TestActOnlySwitchesAllowedInstances(t *testing.T) {
	tests := []struct {
		id, action, call string
		status           int
	}{
		{"delivery-worker-1", ActionCrash, "kill w1", http.StatusAccepted},
		{"delivery-worker-1", ActionStop, "stop w1", http.StatusAccepted},
		{"delivery-worker-2", ActionStart, "start w2", http.StatusAccepted},
		{"delivery-worker-2", ActionCrash, "", http.StatusConflict},
		{"delivery-worker-1", "remove", "", http.StatusNotFound},
		{"delivery-worker-9", ActionStop, "", http.StatusNotFound},
		{"delivery-worker-x", ActionStop, "", http.StatusNotFound},
		{"postgres-1", ActionStop, "", http.StatusNotFound},
		{"live-control-1", ActionCrash, "", http.StatusNotFound},
		{"grafana-1", ActionStop, "", http.StatusNotFound},
		{"w1", ActionStop, "", http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.id+" "+tt.action, func(t *testing.T) {
			f := newFake()
			e := httpx.New(zap.NewNop())
			(&Server{Instances: NewInstances(f, ServicesOf(mode.DurableJobs), zap.NewNop())}).Register(e)
			req := httptest.NewRequest(http.MethodPost, "/instances/"+tt.id+"/"+tt.action, strings.NewReader("{}"))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			if rec.Code != tt.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tt.status, rec.Body)
			}
			if tt.call == "" {
				if len(f.calls) != 0 {
					t.Fatalf("unexpected call %q", <-f.calls)
				}
				return
			}
			select {
			case got := <-f.calls:
				if got != tt.call {
					t.Fatalf("called %q, want %q", got, tt.call)
				}
			case <-time.After(time.Second):
				t.Fatal("no call to Docker")
			}
		})
	}
}

func TestActionsRequireJSON(t *testing.T) {
	f := newFake()
	e := httpx.New(zap.NewNop())
	(&Server{Instances: NewInstances(f, ServicesOf(mode.DurableJobs), zap.NewNop())}).Register(e)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/instances/delivery-worker-1/crash", nil))
	if rec.Code != http.StatusUnsupportedMediaType || len(f.calls) != 0 {
		t.Fatalf("status %d, %d calls", rec.Code, len(f.calls))
	}
}

func TestSamplesRejectUnknownKind(t *testing.T) {
	e := httpx.New(zap.NewNop())
	(&Server{Samples: &Samples{}}).Register(e)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/samples/endpoints", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}

func TestRepeatNeedsAnInbox(t *testing.T) {
	e := httpx.New(zap.NewNop())
	(&Server{Repeater: &Repeater{}}).Register(e)
	req := httptest.NewRequest(http.MethodPost, "/events/repeat", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404", rec.Code)
	}
}

func TestRepeatedMessagePassesTheBroker(t *testing.T) {
	payload := `{"id":"evt_1","type":"order.created","merchant_id":"mer_1"}`
	msg, id, err := repeatedMessage([]byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	if id != "evt_1" || msg.Subject != "events.mer_1.order.created" || string(msg.Data) != payload {
		t.Fatalf("got %q on %q: %s", id, msg.Subject, msg.Data)
	}
	if len(msg.Header) != 0 {
		t.Fatalf("headers %v: NATS would drop a message with an ID it knows", msg.Header)
	}
}

func TestRawJSON(t *testing.T) {
	for in, want := range map[string]string{`{"b":1,"a":2}`: `{"b":1,"a":2}`, `not json`: `"not json"`} {
		var r rawJSON
		if err := r.Scan(in); err != nil {
			t.Fatal(err)
		}
		if got, err := json.Marshal(r); err != nil || string(got) != want {
			t.Fatalf("got %s (%v), want %s", got, err, want)
		}
	}
}

func TestListInstances(t *testing.T) {
	got, err := NewInstances(newFake(), ServicesOf(mode.DurableJobs), zap.NewNop()).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, in := range got {
		lines = append(lines, in.ID+" "+in.State)
	}
	want := []string{"commerce-api-1 starting", "postgres-1 running", "delivery-worker-1 running", "delivery-worker-2 crashed"}
	if !slices.Equal(lines, want) {
		t.Fatalf("got %q, want %q", lines, want)
	}
}

func TestInstancesOfOtherStagesAreHidden(t *testing.T) {
	in := NewInstances(newFake(), ServicesOf(mode.Sync), zap.NewNop())
	got, err := in.List(context.Background())
	if err != nil || len(got) != 2 || got[0].Service != "commerce-api" || got[1].Service != "postgres" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if err := in.Act(context.Background(), "delivery-worker-1", ActionCrash); err == nil {
		t.Fatal("switched a service that the stage does not have")
	}
}

func TestServicesOf(t *testing.T) {
	for m, want := range map[string]string{
		mode.Sync:        "commerce-api postgres",
		mode.AsyncDirect: "commerce-api postgres nats webhook-dispatcher",
		mode.OutboxInbox: "commerce-api postgres outbox-relay nats webhook-dispatcher",
		mode.DurableJobs: "commerce-api postgres outbox-relay nats webhook-dispatcher delivery-worker",
	} {
		if got := strings.Join(ServicesOf(m), " "); got != want {
			t.Errorf("%s: got %q, want %q", m, got, want)
		}
	}
}

func TestWhere(t *testing.T) {
	var w where
	if w.String() != "true" {
		t.Fatalf("got %q without conditions", w.String())
	}
	w.add("a = $%d", 1)
	w.add("b = $%d", 2)
	if w.String() != "a = $1 AND b = $2" || len(w.args) != 2 {
		t.Fatalf("got %q, %v", w.String(), w.args)
	}
}

func testGenerator(send SendOrder) (*Generator, *time.Time) {
	g := NewGenerator(send, false)
	now := time.Unix(1_800_000_000, 0)
	g.now = func() time.Time { return now }
	g.watchedAt = now
	g.SetMerchants([]string{"a", "b"})
	return g, &now
}

func ptr[T any](v T) *T { return &v }

func TestStepSendsAtTheConfiguredRate(t *testing.T) {
	g, _ := testGenerator(nil)
	if err := g.Apply(LoadPatch{OrdersPerSecond: ptr(30.0)}); err != nil {
		t.Fatal(err)
	}
	var due float64
	for range 50 { // one second
		due = g.step(due, tick)
	}
	if n := len(g.jobs); n < 29 || n > 30 {
		t.Fatalf("%d orders in one second, want 30", n)
	}
	if err := g.Apply(LoadPatch{Paused: ptr(true)}); err != nil {
		t.Fatal(err)
	}
	before := len(g.jobs)
	g.step(0, time.Second)
	if len(g.jobs) != before {
		t.Fatal("orders sent while paused")
	}
}

func TestStepCountsSkippedOrders(t *testing.T) {
	g, _ := testGenerator(nil)
	_ = g.Apply(LoadPatch{OrdersPerSecond: ptr(100.0)})
	g.step(0, time.Second)
	if got := g.Snapshot().Skipped; got != 100-senders {
		t.Fatalf("skipped %d, want %d", got, 100-senders)
	}
}

func TestBurstWaitsForFreeSenders(t *testing.T) {
	g, _ := testGenerator(nil)
	_ = g.Apply(LoadPatch{OrdersPerSecond: ptr(0.0), Burst: ptr(100)})
	g.step(0, tick)
	if l := g.Snapshot(); l.BurstLeft != 100-senders || l.Skipped != 0 {
		t.Fatalf("burst left %d, skipped %d", l.BurstLeft, l.Skipped)
	}
	// Regular orders that find no free sender join the burst.
	_ = g.Apply(LoadPatch{OrdersPerSecond: ptr(5.0)})
	g.step(0, time.Second)
	if l := g.Snapshot(); l.BurstLeft != 100-senders+5 || l.Skipped != 0 {
		t.Fatalf("burst left %d, skipped %d", l.BurstLeft, l.Skipped)
	}
}

func TestGeneratorPausesWithoutAPage(t *testing.T) {
	g, now := testGenerator(nil)
	*now = now.Add(watchTimeout)
	g.step(0, time.Second)
	if len(g.jobs) != 0 {
		t.Fatal("orders sent although no page is open")
	}
	g.Watch()
	g.step(0, time.Second)
	if len(g.jobs) == 0 {
		t.Fatal("no orders after the page returned")
	}
}

func TestPickFollowsShares(t *testing.T) {
	g, _ := testGenerator(nil)
	if err := g.Apply(LoadPatch{Shares: map[string]float64{"a": 3, "b": 1}}); err != nil {
		t.Fatal(err)
	}
	for r, want := range map[float64]string{0: "a", 0.74: "a", 0.76: "b", 0.999: "b"} {
		if got, ok := g.pick(r); !ok || got != want {
			t.Errorf("pick(%v) = %q, want %q", r, got, want)
		}
	}
	_ = g.Apply(LoadPatch{Shares: map[string]float64{"a": 0, "b": 0}})
	if _, ok := g.pick(0.5); ok {
		t.Error("picked a merchant although every share is 0")
	}
}

func TestApplyRejectsInvalidValuesWithoutChanges(t *testing.T) {
	g, _ := testGenerator(nil)
	for _, p := range []LoadPatch{
		{OrdersPerSecond: ptr(-1.0)},
		{OrdersPerSecond: ptr(float64(MaxOrdersPerSecond + 1))},
		{Burst: ptr(0)},
		{Burst: ptr(MaxBurst + 1)},
		{OrdersPerSecond: ptr(9.0), Shares: map[string]float64{"nobody": 1}},
		{OrdersPerSecond: ptr(9.0), Shares: map[string]float64{"a": maxShare + 1}},
	} {
		if err := g.Apply(p); err == nil {
			t.Errorf("accepted %+v", p)
		}
	}
	if l := g.Snapshot(); l.OrdersPerSecond != defaultRate || l.BurstLeft != 0 || l.Shares["a"] != defaultShare {
		t.Fatalf("settings changed: %+v", l)
	}
}

func TestRatesAndTotals(t *testing.T) {
	g, now := testGenerator(nil)
	for range 5 {
		g.record("a", []Call{{Duration: 10 * time.Millisecond}, {Duration: 20 * time.Millisecond}})
		g.record("b", []Call{{Duration: 30 * time.Millisecond}, {Duration: time.Second, Err: errors.New("no answer")}})
		*now = now.Add(time.Second)
	}
	l := g.Snapshot()
	if l.EventRate != 3 || l.ErrorRate != 1 || l.Orders != 10 || l.Errors != 5 || l.LastError != "no answer" {
		t.Fatalf("got %+v", l)
	}
	if l.ResponseP95MS == nil || *l.ResponseP95MS != 1000 {
		t.Fatalf("95th percentile %v, want 1000", l.ResponseP95MS)
	}
	if rs := g.Responses(); len(rs) != 20 || !rs[0].OK || rs[3].OK || rs[3].MerchantID != "b" {
		t.Fatalf("got %+v", rs)
	}
	*now = now.Add(11 * time.Second)
	if l := g.Snapshot(); l.EventRate != 0 || l.ResponseP95MS != nil {
		t.Fatalf("got %+v after a quiet period", l)
	}
}

func TestOrderAPITakesTheSteps(t *testing.T) {
	var paths []string
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Errorf("missing token")
		}
		paths = append(paths, r.URL.Path)
		if fail && strings.HasSuffix(r.URL.Path, "/pay") {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"order":{"id":"ord_1"}}`))
	}))
	defer srv.Close()
	send := OrderAPI(srv.URL, "token")
	calls := send(context.Background(), "m1", fullOrder)
	if len(calls) != 4 || slices.ContainsFunc(calls, func(c Call) bool { return c.Err != nil }) {
		t.Fatalf("got %+v", calls)
	}
	order := "/v1/merchants/m1/orders/ord_1"
	if want := []string{"/v1/merchants/m1/orders", order + "/pay", order + "/ship", order + "/deliver"}; !slices.Equal(paths, want) {
		t.Fatalf("called %q", paths)
	}
	paths, fail = nil, true
	if calls := send(context.Background(), "m1", fullOrder); len(calls) != 2 || calls[0].Err != nil || calls[1].Err == nil {
		t.Fatalf("got %+v; want one confirmed event and an error", calls)
	}
	if len(paths) != 2 {
		t.Fatalf("a failed request was repeated: %q", paths)
	}
}

func TestOwnerHost(t *testing.T) {
	if got := ownerHost("0123456789ab/wrk_01"); got != "0123456789ab" {
		t.Fatal(got)
	}
}
