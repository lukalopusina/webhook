package webhook

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/migrations"
	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/id"
)

// The fencing tests run against a real PostgreSQL given by TEST_DATABASE_URL
// (see make test-db) and are skipped without it. They migrate the database
// and truncate its tables, so it must be a throwaway one.

const (
	codeA    = 200 // worker A's response, to tell whose result closed the job
	codeB    = 202
	codeC    = 204
	codeFail = 503
)

func testStore(t *testing.T) (*Store, *sqlx.DB) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	database, err := db.Connect(ctx, url, 4, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for _, set := range migrations.Sets() {
		provider, err := db.Migrator(database.DB, set, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := provider.Up(ctx); err != nil {
			t.Fatalf("migrate %s: %v", set.Name, err)
		}
	}
	return NewStore(database), database
}

// seedJob empties the tables and records one event with one due delivery
// job, the way the dispatcher does in stage 5. It returns the merchant and
// delivery IDs.
func seedJob(t *testing.T, s *Store, d *sqlx.DB) (string, string) {
	t.Helper()
	ctx := context.Background()
	mustExec(t, d, `TRUNCATE commerce.merchants, webhooks.events, webhooks.inbox CASCADE`)
	merchant := id.New("mer")
	mustExec(t, d, `INSERT INTO commerce.merchants (id, name) VALUES ($1, 'test')`, merchant)
	ep, err := s.CreateEndpoint(ctx, Endpoint{MerchantID: merchant, URL: "http://receiver.test/hook",
		Secret: "whsec_test", EventTypes: []string{"order.created"}})
	if err != nil {
		t.Fatal(err)
	}
	e := event.Event{ID: id.New("evt"), Type: "order.created", MerchantID: merchant, OccurredAt: time.Now().UTC()}
	deliveries, _, err := s.RecordEventOnce(ctx, "test", e, []byte(`{}`), []Endpoint{ep}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("recorded %d deliveries, want 1", len(deliveries))
	}
	return merchant, deliveries[0].ID
}

func mustExec(t *testing.T, d *sqlx.DB, query string, args ...any) {
	t.Helper()
	if _, err := d.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

// claim claims the only due job for owner with a lease long enough that it
// expires only through expireLease.
func claim(t *testing.T, s *Store, owner, deliveryID string) Job {
	t.Helper()
	jobs, err := s.ClaimJobs(context.Background(), owner, time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].ID != deliveryID {
		t.Fatalf("%s claimed %d jobs, want delivery %s", owner, len(jobs), deliveryID)
	}
	return jobs[0]
}

func expireLease(t *testing.T, d *sqlx.DB, deliveryID string) {
	t.Helper()
	mustExec(t, d, `UPDATE webhooks.deliveries SET next_attempt_at = now() - interval '1 second' WHERE id = $1`, deliveryID)
}

// complete reports an attempt of j with HTTP code; status is what the worker
// decided from it.
func complete(t *testing.T, s *Store, j Job, owner string, code int, status string) bool {
	t.Helper()
	a := Attempt{Number: j.Attempt, StartedAt: time.Now().UTC(), DurationMS: 5, StatusCode: code}
	owned, err := s.CompleteJob(context.Background(), j, owner, a, status, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return owned
}

type jobState struct {
	Status         string  `db:"status"`
	LeaseOwner     *string `db:"lease_owner"`
	AttemptCount   int     `db:"attempt_count"`
	AttemptsBase   int     `db:"attempts_base"`
	LastStatusCode *int    `db:"last_status_code"`
	Completed      bool    `db:"completed"`
}

func stateOf(t *testing.T, d *sqlx.DB, deliveryID string) jobState {
	t.Helper()
	var st jobState
	if err := d.Get(&st, `SELECT status, lease_owner, attempt_count, attempts_base, last_status_code,
	                             completed_at IS NOT NULL AS completed
	                      FROM webhooks.deliveries WHERE id = $1`, deliveryID); err != nil {
		t.Fatal(err)
	}
	return st
}

func checkState(t *testing.T, d *sqlx.DB, deliveryID string, status, owner string, attempts, base, code int) {
	t.Helper()
	st := stateOf(t, d, deliveryID)
	gotOwner, gotCode := "", 0
	if st.LeaseOwner != nil {
		gotOwner = *st.LeaseOwner
	}
	if st.LastStatusCode != nil {
		gotCode = *st.LastStatusCode
	}
	if st.Status != status || gotOwner != owner || st.AttemptCount != attempts || st.AttemptsBase != base || gotCode != code {
		t.Errorf("delivery = {status %s, owner %q, attempt_count %d, attempts_base %d, last_status_code %d}, "+
			"want {%s, %q, %d, %d, %d}", st.Status, gotOwner, st.AttemptCount, st.AttemptsBase, gotCode,
			status, owner, attempts, base, code)
	}
	if want := status == StatusSucceeded || status == StatusFailed; st.Completed != want {
		t.Errorf("completed_at set = %v, want %v", st.Completed, want)
	}
}

// checkAttempts compares the recorded attempts (attempt number -> status
// code), whether or not their result was accepted.
func checkAttempts(t *testing.T, d *sqlx.DB, deliveryID string, want map[int]int) {
	t.Helper()
	var rows []struct {
		Number int `db:"attempt_number"`
		Code   int `db:"status_code"`
	}
	if err := d.Select(&rows, `SELECT attempt_number, COALESCE(status_code, 0) AS status_code
	                           FROM webhooks.delivery_attempts WHERE delivery_id = $1`, deliveryID); err != nil {
		t.Fatal(err)
	}
	got := map[int]int{}
	for _, r := range rows {
		got[r.Number] = r.Code
	}
	if len(got) != len(want) {
		t.Errorf("attempts = %v, want %v", got, want)
		return
	}
	for n, c := range want {
		if got[n] != c {
			t.Errorf("attempts = %v, want %v", got, want)
			return
		}
	}
}

// claimTwice has A claim the job, lets A's lease expire, and has B claim it
// again: A still holds attempt 1 in flight, B attempt 2.
func claimTwice(t *testing.T, s *Store, d *sqlx.DB, deliveryID string) (a, b Job) {
	t.Helper()
	a = claim(t, s, "worker-a", deliveryID)
	expireLease(t, d, deliveryID)
	b = claim(t, s, "worker-b", deliveryID)
	if a.Attempt != 1 || b.Attempt != 2 || a.Recovered || !b.Recovered {
		t.Fatalf("claims: A attempt %d recovered %v, B attempt %d recovered %v; want 1 false, 2 true",
			a.Attempt, a.Recovered, b.Attempt, b.Recovered)
	}
	checkState(t, d, deliveryID, StatusPending, "worker-b", 2, 0, 0)
	return a, b
}

func TestJobFencing(t *testing.T) {
	s, d := testStore(t)

	t.Run("stale success while open closes the job", func(t *testing.T) {
		_, dlv := seedJob(t, s, d)
		a, b := claimTwice(t, s, d, dlv)

		if !complete(t, s, a, "worker-a", codeA, StatusSucceeded) {
			t.Error("A's stale success rejected, want accepted")
		}
		checkState(t, d, dlv, StatusSucceeded, "", 2, 0, codeA)

		if complete(t, s, b, "worker-b", codeB, StatusSucceeded) {
			t.Error("B's success after A's accepted, want rejected")
		}
		checkState(t, d, dlv, StatusSucceeded, "", 2, 0, codeA)
		// The rejected result is still recorded as an attempt.
		checkAttempts(t, d, dlv, map[int]int{1: codeA, 2: codeB})
	})

	t.Run("stale success while open, newer claim fails afterwards", func(t *testing.T) {
		_, dlv := seedJob(t, s, d)
		a, b := claimTwice(t, s, d, dlv)

		if !complete(t, s, a, "worker-a", codeA, StatusSucceeded) {
			t.Error("A's stale success rejected, want accepted")
		}
		if complete(t, s, b, "worker-b", codeFail, StatusRetrying) {
			t.Error("B's failure after A's success accepted, want rejected")
		}
		checkState(t, d, dlv, StatusSucceeded, "", 2, 0, codeA)
		checkAttempts(t, d, dlv, map[int]int{1: codeA, 2: codeFail})
	})

	t.Run("stale failure is rejected", func(t *testing.T) {
		_, dlv := seedJob(t, s, d)
		a, b := claimTwice(t, s, d, dlv)

		if complete(t, s, a, "worker-a", codeFail, StatusRetrying) {
			t.Error("A's stale failure accepted, want rejected")
		}
		checkState(t, d, dlv, StatusPending, "worker-b", 2, 0, 0)
		checkAttempts(t, d, dlv, map[int]int{1: codeFail})

		if !complete(t, s, b, "worker-b", codeB, StatusSucceeded) {
			t.Error("B's success rejected, want accepted")
		}
		checkState(t, d, dlv, StatusSucceeded, "", 2, 0, codeB)
		checkAttempts(t, d, dlv, map[int]int{1: codeFail, 2: codeB})
	})

	t.Run("stale success after the newer claim succeeded is rejected", func(t *testing.T) {
		_, dlv := seedJob(t, s, d)
		a, b := claimTwice(t, s, d, dlv)

		if !complete(t, s, b, "worker-b", codeB, StatusSucceeded) {
			t.Error("B's success rejected, want accepted")
		}
		if complete(t, s, a, "worker-a", codeA, StatusSucceeded) {
			t.Error("A's stale success after B's accepted, want rejected")
		}
		checkState(t, d, dlv, StatusSucceeded, "", 2, 0, codeB)
		checkAttempts(t, d, dlv, map[int]int{1: codeA, 2: codeB})
	})

	t.Run("success from before a replay is rejected", func(t *testing.T) {
		merchant, dlv := seedJob(t, s, d)
		a, b := claimTwice(t, s, d, dlv)

		if !complete(t, s, b, "worker-b", codeFail, StatusFailed) {
			t.Fatal("B's terminal failure rejected, want accepted")
		}
		if err := s.ReplayDelivery(context.Background(), merchant, dlv); err != nil {
			t.Fatal(err)
		}
		checkState(t, d, dlv, StatusPending, "", 2, 2, codeFail)

		c := claim(t, s, "worker-c", dlv)
		if c.Attempt != 3 || c.AttemptsBase != 2 || c.RetryAttempt() != 1 {
			t.Fatalf("C claimed attempt %d, base %d; want 3, 2", c.Attempt, c.AttemptsBase)
		}
		if complete(t, s, a, "worker-a", codeA, StatusSucceeded) {
			t.Error("A's success from before the replay accepted, want rejected")
		}
		checkState(t, d, dlv, StatusPending, "worker-c", 3, 2, codeFail)
		checkAttempts(t, d, dlv, map[int]int{1: codeA, 2: codeFail})

		// Within the replayed generation the stale-success exception applies
		// again: C's lease expires, D claims attempt 4, C's success closes it.
		expireLease(t, d, dlv)
		dj := claim(t, s, "worker-d", dlv)
		if !complete(t, s, c, "worker-c", codeC, StatusSucceeded) {
			t.Error("C's stale success after the replay rejected, want accepted")
		}
		if complete(t, s, dj, "worker-d", codeB, StatusSucceeded) {
			t.Error("D's success after C's accepted, want rejected")
		}
		checkState(t, d, dlv, StatusSucceeded, "", 4, 2, codeC)
		checkAttempts(t, d, dlv, map[int]int{1: codeA, 2: codeFail, 3: codeC, 4: codeB})
	})
}
