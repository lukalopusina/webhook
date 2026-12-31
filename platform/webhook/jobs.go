package webhook

import (
	"context"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"
)

const StatusRetrying = "retrying"

// Job is a claimed delivery with everything a worker needs to send it.
// Attempt is the number reserved for this claim; RetryAttempt counts from
// the last manual replay and is what the retry budget applies to.
type Job struct {
	Delivery
	Attempt      int       `db:"attempt"`
	AttemptsBase int       `db:"attempts_base"`
	Recovered    bool      `db:"recovered"`
	OccurredAt   time.Time `db:"occurred_at"`
	Payload      []byte    `db:"payload"`
	Secret       string    `db:"secret"`
	Enabled      bool      `db:"enabled"`
	Traceparent  *string   `db:"traceparent"`
}

func (j Job) RetryAttempt() int { return j.Attempt - j.AttemptsBase }

func (j Job) Endpoint() Endpoint {
	return Endpoint{ID: j.EndpointID, MerchantID: j.MerchantID, URL: j.EndpointURL, Secret: j.Secret, Enabled: j.Enabled}
}

// claimUpdate leases the rows selected by a CTE named c (id, recovered). The
// attempt number is reserved at claim time, so a worker that dies
// mid-attempt still uses up one attempt, and its late result cannot
// overwrite a newer claim. Recovered is set when the previous lease expired
// without a result.
const claimUpdate = `
		UPDATE webhooks.deliveries d
		SET lease_owner = $1, next_attempt_at = now() + make_interval(secs => $2),
		    attempt_count = d.attempt_count + 1
		FROM c, webhooks.events ev, webhooks.endpoints ep
		WHERE d.id = c.id AND ev.id = d.event_id AND ep.id = d.endpoint_id
		RETURNING d.id, d.event_id, ev.type AS event_type, d.endpoint_id, ep.url AS endpoint_url,
		          d.merchant_id, d.status, d.attempt_count, d.attempt_count AS attempt, d.attempts_base,
		          d.created_at, c.recovered, ev.occurred_at, ev.payload::text AS payload,
		          ep.secret, ep.enabled, d.traceparent`

// ClaimJobs leases up to limit due jobs to owner, oldest first, whatever
// their merchant.
func (s *Store) ClaimJobs(ctx context.Context, owner string, lease time.Duration, limit int) ([]Job, error) {
	jobs := []Job{}
	err := s.db.SelectContext(ctx, &jobs, `
		WITH c AS (
		  SELECT id, lease_owner IS NOT NULL AS recovered FROM webhooks.deliveries
		  WHERE status IN ('pending', 'retrying') AND next_attempt_at <= now()
		  ORDER BY next_attempt_at
		  LIMIT $3 FOR UPDATE SKIP LOCKED)`+claimUpdate,
		owner, lease.Seconds(), limit)
	return jobs, err
}

// MerchantLoad is one merchant's due jobs (counted up to a limit) and jobs
// in flight, i.e. leased and not expired, on any worker.
type MerchantLoad struct {
	MerchantID string `db:"merchant_id"`
	Due        int    `db:"due"`
	InFlight   int    `db:"in_flight"`
}

// claimLockKey serialises isolated claims across all workers, so two claims
// cannot both see a merchant below its limit and together exceed it.
const claimLockKey = 0x776862636c61696d

// ClaimJobsPerMerchant leases due jobs according to allocate, which receives
// every merchant's load and returns how many jobs to claim from each. Claims
// are serialised by a transaction-scoped advisory lock, held for the claim
// only, never during the HTTP calls.
func (s *Store) ClaimJobsPerMerchant(ctx context.Context, owner string, lease time.Duration, limit int,
	allocate func([]MerchantLoad) (map[string]int, error)) ([]Job, error) {
	jobs := []Job{}
	err := withTx(ctx, s.db, func(tx *sqlx.Tx) error {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, claimLockKey); err != nil {
			return err
		}
		loads := []MerchantLoad{}
		if err := tx.SelectContext(ctx, &loads, `
			SELECT m.merchant_id,
			  (SELECT count(*) FROM (
			     SELECT 1 FROM webhooks.deliveries d
			     WHERE d.merchant_id = m.merchant_id AND d.status IN ('pending', 'retrying')
			       AND d.next_attempt_at <= now()
			     LIMIT $1) due) AS due,
			  (SELECT count(*) FROM webhooks.deliveries d
			   WHERE d.merchant_id = m.merchant_id AND d.status IN ('pending', 'retrying')
			     AND d.lease_owner IS NOT NULL AND d.next_attempt_at > now()) AS in_flight
			FROM (SELECT DISTINCT merchant_id FROM webhooks.endpoints) m
			ORDER BY m.merchant_id`, limit); err != nil {
			return err
		}
		alloc, err := allocate(loads)
		if err != nil || len(alloc) == 0 {
			return err
		}
		merchants := make([]string, 0, len(alloc))
		counts := make([]int64, 0, len(alloc))
		for m, n := range alloc {
			merchants = append(merchants, m)
			counts = append(counts, int64(n))
		}
		return tx.SelectContext(ctx, &jobs, `
			WITH a AS (SELECT * FROM unnest($3::text[], $4::bigint[]) AS a(merchant_id, n)),
			c AS (
			  SELECT j.id, j.recovered FROM a CROSS JOIN LATERAL (
			    SELECT id, lease_owner IS NOT NULL AS recovered FROM webhooks.deliveries d
			    WHERE d.merchant_id = a.merchant_id AND d.status IN ('pending', 'retrying')
			      AND d.next_attempt_at <= now()
			    ORDER BY d.next_attempt_at
			    LIMIT a.n FOR UPDATE SKIP LOCKED) j)`+claimUpdate,
			owner, lease.Seconds(), merchants, counts)
	})
	return jobs, err
}

// CompleteJob records the attempt and moves the job to status. next is the
// time of the following attempt when status is retrying. It reports false
// when the lease was lost (another claim took the job after this lease
// expired): only the attempt is recorded and the job is left to the newer
// claim. A success is the exception: it completes the job if it is still
// open, since the receiver has the webhook and further attempts only
// duplicate it; the newer claim's result is then the one discarded. That
// holds only within one replay generation: a success from a claim made
// before a manual replay (attempt <= attempts_base) belongs to the earlier
// generation and must not close the replayed one.
func (s *Store) CompleteJob(ctx context.Context, j Job, owner string, a Attempt, status string, next time.Time) (bool, error) {
	statusCode, errText := nullable(a)
	var nextAt *time.Time
	if status == StatusRetrying {
		nextAt = &next
	}
	owned := false
	err := withTx(ctx, s.db, func(tx *sqlx.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO webhooks.delivery_attempts
			   (delivery_id, attempt_number, started_at, duration_ms, status_code, error, response_body)
			 VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
			j.ID, a.Number, a.StartedAt, a.DurationMS, statusCode, errText, a.ResponseBody); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE webhooks.deliveries
			 SET status = $3, last_status_code = $4, last_error = $5, next_attempt_at = $6, lease_owner = NULL,
			     completed_at = CASE WHEN $3 IN ('succeeded', 'failed') THEN now() END
			 WHERE id = $1 AND ((lease_owner = $2 AND attempt_count = $7)
			                    OR ($3 = 'succeeded' AND status IN ('pending', 'retrying') AND $7 > attempts_base))`,
			j.ID, owner, status, statusCode, errText, nextAt, j.Attempt)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		owned = n == 1
		return nil
	})
	return owned, err
}

// DeferJob releases a claimed job unsent until wait from now and gives back
// the attempt number the claim reserved. It reports false when the lease was
// already lost.
func (s *Store) DeferJob(ctx context.Context, j Job, owner string, wait time.Duration) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE webhooks.deliveries
		 SET lease_owner = NULL, next_attempt_at = now() + make_interval(secs => $3),
		     attempt_count = attempt_count - 1
		 WHERE id = $1 AND lease_owner = $2 AND attempt_count = $4`,
		j.ID, owner, wait.Seconds(), j.Attempt)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

var ErrNotReplayable = errors.New("only failed deliveries can be replayed")

// ReplayDelivery schedules a terminally failed delivery again with a fresh
// retry budget. Delivery workers pick it up; earlier stages have none.
func (s *Store) ReplayDelivery(ctx context.Context, merchantID, deliveryID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE webhooks.deliveries
		 SET status = 'pending', next_attempt_at = now(), attempts_base = attempt_count,
		     completed_at = NULL, lease_owner = NULL
		 WHERE id = $1 AND merchant_id = $2 AND status = 'failed'`, deliveryID, merchantID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.GetDelivery(ctx, merchantID, deliveryID); err != nil {
			return err
		}
		return ErrNotReplayable
	}
	return nil
}

// JobQueue counts open jobs: due (waiting for a worker), scheduled (waiting
// for a retry time), and leased (being attempted, or lease not yet expired),
// plus how long the oldest due job has waited.
type JobQueue struct {
	Due        int64   `db:"due"`
	Scheduled  int64   `db:"scheduled"`
	Leased     int64   `db:"leased"`
	OldestDueS float64 `db:"oldest_due_s"`
}

func (s *Store) JobQueue(ctx context.Context) (JobQueue, error) {
	var q JobQueue
	err := s.db.GetContext(ctx, &q, `
		SELECT count(*) FILTER (WHERE lease_owner IS NULL AND next_attempt_at <= now()) AS due,
		       count(*) FILTER (WHERE lease_owner IS NULL AND next_attempt_at > now()) AS scheduled,
		       count(*) FILTER (WHERE lease_owner IS NOT NULL) AS leased,
		       COALESCE(EXTRACT(EPOCH FROM now() - min(next_attempt_at)
		         FILTER (WHERE lease_owner IS NULL AND next_attempt_at <= now())), 0)::float8 AS oldest_due_s
		FROM webhooks.deliveries
		WHERE status IN ('pending', 'retrying') AND next_attempt_at IS NOT NULL`)
	return q, err
}

// PurgeDeliveries deletes finished deliveries and their attempts older than
// retention, in batches. Open jobs are never deleted. Recorded events are
// kept: they are the event history and the reference for loss accounting.
func (s *Store) PurgeDeliveries(ctx context.Context, retention time.Duration, batch int) (int64, error) {
	var total int64
	for {
		res, err := s.db.ExecContext(ctx, `
			WITH d AS (
			  SELECT id FROM webhooks.deliveries
			  WHERE completed_at < now() - make_interval(secs => $1) AND status IN ('succeeded', 'failed')
			  LIMIT $2 FOR UPDATE SKIP LOCKED),
			a AS (DELETE FROM webhooks.delivery_attempts WHERE delivery_id IN (SELECT id FROM d))
			DELETE FROM webhooks.deliveries WHERE id IN (SELECT id FROM d)`, retention.Seconds(), batch)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
		if n < int64(batch) {
			return total, nil
		}
	}
}

func nullable(a Attempt) (statusCode *int, errText *string) {
	if a.StatusCode != 0 {
		statusCode = &a.StatusCode
	}
	if a.Error != "" {
		errText = &a.Error
	}
	return statusCode, errText
}
