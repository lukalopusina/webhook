// Command reconcile checks, per business change, what happened to it after
// an experiment run, so loss and duplicates are counted per ID rather than
// from aggregate totals. For orders created in [since, until) it compares
//
//	committed changes (orders.version)   -> recorded events (webhooks.events)
//	recorded events x subscribed endpoints -> delivery records
//	delivery records                      -> HTTP attempts (delivery_attempts)
//	delivery records                      -> receipts (merchant-simulator log)
//
// and prints a JSON report. Duplicates are kept apart by kind: business
// events, broker messages (recognised by the inbox), delivery records,
// HTTP requests after the receiver had accepted the webhook, and business
// effects (one event accepted under two delivery IDs).
//
//	reconcile -since 2026-12-21T10:00:00Z [-until ...]
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/jmoiron/sqlx"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/env"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "reconcile:", err)
		os.Exit(1)
	}
}

func run() error {
	var l env.Loader
	databaseURL := l.String("DATABASE_URL", "postgres://webhooks:webhooks@localhost:15432/webhooks?sslmode=disable")
	simulatorURL := l.String("SIMULATOR_URL", "http://localhost:18090")
	if err := l.Err(); err != nil {
		return err
	}
	sinceFlag := flag.String("since", "", "start of the run (RFC 3339), required")
	untilFlag := flag.String("until", "", "end of the run (RFC 3339), default now")
	noReceipts := flag.Bool("no-receipts", false, "skip the simulator's receipt log")
	flag.Parse()
	since, err := time.Parse(time.RFC3339Nano, *sinceFlag)
	if err != nil {
		return fmt.Errorf("-since: %w", err)
	}
	until := time.Now()
	if *untilFlag != "" {
		if until, err = time.Parse(time.RFC3339Nano, *untilFlag); err != nil {
			return fmt.Errorf("-until: %w", err)
		}
	}

	ctx := context.Background()
	pg, err := db.Connect(ctx, databaseURL, 2, zap.NewNop())
	if err != nil {
		return err
	}
	defer pg.Close()

	rep := Report{Since: since, Until: until}
	if err := countEvents(ctx, pg, &rep); err != nil {
		return fmt.Errorf("events: %w", err)
	}
	dels, err := loadDeliveries(ctx, pg, since, until)
	if err != nil {
		return fmt.Errorf("deliveries: %w", err)
	}
	for _, d := range dels {
		rep.Deliveries.Recorded++
		switch d.Status {
		case "succeeded":
			rep.Deliveries.Succeeded++
		case "failed":
			rep.Deliveries.Failed++
		default:
			rep.Deliveries.Open++
		}
		rep.Attempts.Total += d.Attempts
		rep.Attempts.AfterSuccess += d.AfterSuccess
		rep.Attempts.Unrecorded += max(d.AttemptCount-d.Attempts, 0)
	}
	if !*noReceipts {
		receipts, err := fetchReceipts(ctx, simulatorURL, since)
		if err != nil {
			return fmt.Errorf("receipts: %w", err)
		}
		r := matchReceipts(dels, receipts)
		rep.Receipts = &r
		rep.NotDelivered = rep.Deliveries.Missing + rep.Deliveries.Recorded - r.DeliveredIDs
	}

	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	return out.Encode(rep)
}

type Report struct {
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	Orders int64     `json:"orders"`
	Events struct {
		// Expected is the number of committed changes: every change bumps
		// the order version and must produce exactly one event.
		Expected int64 `json:"expected"`
		Recorded int64 `json:"recorded"`
		// Missing changes have no recorded event. Those still in the outbox
		// are delayed rather than lost.
		Missing           int64 `json:"missing"`
		OutboxUnpublished int64 `json:"outbox_unpublished"`
		// DuplicateBusiness counts extra events recorded for one change
		// under different event IDs.
		DuplicateBusiness int64 `json:"duplicate_business"`
		// DuplicateBroker counts copies of recorded events that reached the
		// dispatcher again and were recognised by the inbox (stage 4+).
		DuplicateBroker int64 `json:"duplicate_broker"`
	} `json:"events"`
	Deliveries struct {
		// Expected is one per recorded event and endpoint subscribed to its
		// type, by the subscriptions at the end of the run.
		Expected  int64 `json:"expected"`
		Recorded  int64 `json:"recorded"`
		Missing   int64 `json:"missing"`
		Duplicate int64 `json:"duplicate_records"`
		Succeeded int64 `json:"succeeded"`
		Failed    int64 `json:"failed"`
		Open      int64 `json:"open"`
	} `json:"deliveries"`
	Attempts struct {
		Total int64 `json:"total"`
		// AfterSuccess counts recorded attempts with a higher number than
		// the delivery's first successful one.
		AfterSuccess int64 `json:"after_success"`
		// Unrecorded counts attempt numbers reserved by a claim that never
		// recorded a result: the worker died or lost its lease (stage 5+).
		Unrecorded int64 `json:"unrecorded"`
	} `json:"attempts"`
	Receipts *ReceiptReport `json:"receipts,omitempty"`
	// NotDelivered counts expected deliveries the receiver never accepted.
	NotDelivered int64 `json:"not_delivered"`
}

func countEvents(ctx context.Context, pg *sqlx.DB, rep *Report) error {
	return pg.QueryRowxContext(ctx, `
		WITH o AS (SELECT id, version FROM commerce.orders WHERE created_at >= $1 AND created_at < $2),
		exp AS (SELECT o.id AS order_id, g AS seq FROM o, generate_series(1, o.version) g),
		ev AS (SELECT e.id, e.merchant_id, e.type, e.payload->'data'->>'order_id' AS order_id,
		              (e.payload->>'sequence')::int AS seq
		       FROM webhooks.events e
		       WHERE e.occurred_at >= $1 AND e.payload->'data'->>'order_id' IN (SELECT id FROM o)),
		pairs AS (SELECT ev.id AS event_id, ep.id AS endpoint_id FROM ev
		          JOIN webhooks.endpoints ep ON ep.merchant_id = ev.merchant_id AND ep.enabled
		          JOIN webhooks.event_subscriptions s ON s.endpoint_id = ep.id AND s.event_type = ev.type)
		SELECT (SELECT count(*) FROM o),
		       (SELECT count(*) FROM exp),
		       (SELECT count(*) FROM ev),
		       (SELECT count(*) FROM exp WHERE NOT EXISTS
		          (SELECT 1 FROM ev WHERE ev.order_id = exp.order_id AND ev.seq = exp.seq)),
		       (SELECT count(*) FROM commerce.outbox WHERE published_at IS NULL AND created_at >= $1),
		       (SELECT COALESCE(sum(n - 1), 0) FROM
		          (SELECT count(*) AS n FROM ev GROUP BY order_id, seq HAVING count(*) > 1) x),
		       (SELECT COALESCE(sum(duplicates), 0) FROM webhooks.inbox WHERE message_id IN (SELECT id FROM ev)),
		       (SELECT count(*) FROM pairs),
		       (SELECT count(*) FROM pairs p WHERE NOT EXISTS
		          (SELECT 1 FROM webhooks.deliveries d WHERE d.event_id = p.event_id AND d.endpoint_id = p.endpoint_id)),
		       (SELECT COALESCE(sum(n - 1), 0) FROM
		          (SELECT count(*) AS n FROM webhooks.deliveries d WHERE d.event_id IN (SELECT id FROM ev)
		           GROUP BY d.event_id, d.endpoint_id HAVING count(*) > 1) x)`,
		rep.Since, rep.Until).Scan(&rep.Orders, &rep.Events.Expected, &rep.Events.Recorded, &rep.Events.Missing,
		&rep.Events.OutboxUnpublished, &rep.Events.DuplicateBusiness, &rep.Events.DuplicateBroker,
		&rep.Deliveries.Expected, &rep.Deliveries.Missing, &rep.Deliveries.Duplicate)
}

// Delivery is one delivery record with its attempts summarised.
type Delivery struct {
	ID           string `db:"id"`
	EventID      string `db:"event_id"`
	Status       string `db:"status"`
	AttemptCount int64  `db:"attempt_count"`
	Attempts     int64  `db:"attempts"`
	AfterSuccess int64  `db:"after_success"`
}

func loadDeliveries(ctx context.Context, pg *sqlx.DB, since, until time.Time) (map[string]Delivery, error) {
	rows := []Delivery{}
	err := pg.SelectContext(ctx, &rows, `
		WITH ev AS (SELECT e.id FROM webhooks.events e
		            WHERE e.occurred_at >= $1 AND e.payload->'data'->>'order_id' IN
		              (SELECT id FROM commerce.orders WHERE created_at >= $1 AND created_at < $2))
		SELECT d.id, d.event_id, d.status, d.attempt_count, count(a.attempt_number) AS attempts,
		       count(a.attempt_number) FILTER (WHERE a.attempt_number > s.first) AS after_success
		FROM webhooks.deliveries d
		LEFT JOIN webhooks.delivery_attempts a ON a.delivery_id = d.id
		LEFT JOIN LATERAL (SELECT min(attempt_number) AS first FROM webhooks.delivery_attempts x
		                   WHERE x.delivery_id = d.id AND x.error IS NULL
		                     AND x.status_code BETWEEN 200 AND 299) s ON true
		WHERE d.event_id IN (SELECT id FROM ev)
		GROUP BY d.id, d.event_id, d.status, d.attempt_count, s.first`, since, until)
	out := make(map[string]Delivery, len(rows))
	for _, d := range rows {
		out[d.ID] = d
	}
	return out, err
}

// Receipt is the part of a simulator receipt the reconciliation uses.
type Receipt struct {
	Receiver  string `json:"receiver"`
	WebhookID string `json:"webhook_id"`
	EventID   string `json:"event_id"`
	Status    int    `json:"status"`
}

func (r Receipt) accepted() bool { return r.Status >= 200 && r.Status < 300 }

func fetchReceipts(ctx context.Context, base string, since time.Time) ([]Receipt, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		base+"/control/receipts?since="+url.QueryEscape(since.Format(time.RFC3339Nano)), nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("GET /control/receipts: %s: %s", resp.Status, b)
	}
	var out []Receipt
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var r Receipt
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, fmt.Errorf("parse receipt: %w", err)
		}
		out = append(out, r)
	}
	return out, sc.Err()
}

type ReceiptReport struct {
	// Total and Accepted count requests for deliveries of this run.
	Total    int64 `json:"total"`
	Accepted int64 `json:"accepted"`
	// DeliveredIDs counts delivery IDs accepted at least once.
	DeliveredIDs int64 `json:"delivered_ids"`
	// AfterAccepted counts requests that arrived after the receiver had
	// already accepted the same delivery ID: external duplicates, which an
	// idempotent receiver absorbs.
	AfterAccepted int64 `json:"after_accepted"`
	// DuplicateEffects counts events a receiver accepted under more than
	// one delivery ID (beyond the first): duplicates that deduplication by
	// delivery ID cannot absorb.
	DuplicateEffects int64 `json:"duplicate_effects"`
	// SucceededWithoutReceipt: the sender recorded success, but the
	// receiver has no accepted request for that delivery.
	SucceededWithoutReceipt int64 `json:"succeeded_without_receipt"`
	// AcceptedFailed and AcceptedOpen: the receiver accepted the delivery,
	// but the sender recorded it as failed or still has it open (an
	// unknown outcome on the sender's side).
	AcceptedFailed int64 `json:"accepted_failed"`
	AcceptedOpen   int64 `json:"accepted_open"`
	// Unknown counts requests for this run's events under a delivery ID
	// that has no delivery record.
	Unknown int64 `json:"unknown"`
}

func matchReceipts(dels map[string]Delivery, receipts []Receipt) ReceiptReport {
	events := make(map[string]bool, len(dels))
	for _, d := range dels {
		events[d.EventID] = true
	}
	var r ReceiptReport
	accepted := map[string]bool{}
	effects := map[[2]string]map[string]bool{}
	for _, rc := range receipts {
		d, ok := dels[rc.WebhookID]
		if !ok {
			if events[rc.EventID] {
				r.Unknown++
			}
			continue
		}
		r.Total++
		if accepted[d.ID] {
			r.AfterAccepted++
		}
		if !rc.accepted() {
			continue
		}
		r.Accepted++
		accepted[d.ID] = true
		key := [2]string{rc.Receiver, rc.EventID}
		if effects[key] == nil {
			effects[key] = map[string]bool{}
		}
		effects[key][d.ID] = true
	}
	for _, ids := range effects {
		r.DuplicateEffects += int64(len(ids) - 1)
	}
	for id, d := range dels {
		switch {
		case accepted[id] && d.Status == "failed":
			r.AcceptedFailed++
		case accepted[id] && d.Status != "succeeded":
			r.AcceptedOpen++
		case !accepted[id] && d.Status == "succeeded":
			r.SucceededWithoutReceipt++
		}
	}
	r.DeliveredIDs = int64(len(accepted))
	return r
}
