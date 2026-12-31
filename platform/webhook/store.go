// Package webhook owns endpoints, subscriptions, recorded events, deliveries,
// and delivery attempts.
package webhook

import (
	"context"
	"time"

	"github.com/jmoiron/sqlx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/id"
)

const (
	StatusPending   = "pending"
	StatusSucceeded = "succeeded"
	StatusFailed    = "failed"
)

type Endpoint struct {
	ID          string         `db:"id" json:"id"`
	MerchantID  string         `db:"merchant_id" json:"merchant_id"`
	URL         string         `db:"url" json:"url"`
	Description string         `db:"description" json:"description"`
	Secret      string         `db:"secret" json:"secret"`
	Enabled     bool           `db:"enabled" json:"enabled"`
	EventTypes  db.StringArray `db:"event_types" json:"event_types"`
	CreatedAt   time.Time      `db:"created_at" json:"created_at"`
}

type Delivery struct {
	ID             string     `db:"id" json:"id"`
	EventID        string     `db:"event_id" json:"event_id"`
	EventType      string     `db:"event_type" json:"event_type"`
	EndpointID     string     `db:"endpoint_id" json:"endpoint_id"`
	EndpointURL    string     `db:"endpoint_url" json:"endpoint_url"`
	MerchantID     string     `db:"merchant_id" json:"merchant_id"`
	Status         string     `db:"status" json:"status"`
	AttemptCount   int        `db:"attempt_count" json:"attempt_count"`
	LastStatusCode *int       `db:"last_status_code" json:"last_status_code"`
	LastError      *string    `db:"last_error" json:"last_error"`
	CreatedAt      time.Time  `db:"created_at" json:"created_at"`
	CompletedAt    *time.Time `db:"completed_at" json:"completed_at"`
	NextAttemptAt  *time.Time `db:"next_attempt_at" json:"next_attempt_at,omitempty"`
	Attempts       []Attempt  `db:"-" json:"attempts,omitempty"`
}

type RecordedEvent struct {
	ID         string    `db:"id" json:"id"`
	MerchantID string    `db:"merchant_id" json:"merchant_id"`
	Type       string    `db:"type" json:"type"`
	OccurredAt time.Time `db:"occurred_at" json:"occurred_at"`
	Payload    db.JSON   `db:"payload" json:"payload"`
	RecordedAt time.Time `db:"recorded_at" json:"recorded_at"`
}

type Store struct {
	db *sqlx.DB
}

func NewStore(db *sqlx.DB) *Store { return &Store{db: db} }

func withTx(ctx context.Context, d *sqlx.DB, fn func(*sqlx.Tx) error) error {
	tx, err := d.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) CreateEndpoint(ctx context.Context, ep Endpoint) (Endpoint, error) {
	ep.ID = id.New("ep")
	ep.Enabled = true
	err := withTx(ctx, s.db, func(tx *sqlx.Tx) error {
		err := tx.GetContext(ctx, &ep.CreatedAt,
			`INSERT INTO webhooks.endpoints (id, merchant_id, url, description, secret)
			 VALUES ($1, $2, $3, $4, $5) RETURNING created_at`,
			ep.ID, ep.MerchantID, ep.URL, ep.Description, ep.Secret)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx,
			`INSERT INTO webhooks.event_subscriptions (endpoint_id, event_type)
			 SELECT $1, unnest($2::text[])`, ep.ID, []string(ep.EventTypes))
		return err
	})
	return ep, err
}

const endpointSelect = `
	SELECT e.id, e.merchant_id, e.url, e.description, e.secret, e.enabled,
	       COALESCE(array_agg(s.event_type ORDER BY s.event_type) FILTER (WHERE s.event_type IS NOT NULL), '{}') AS event_types,
	       e.created_at
	FROM webhooks.endpoints e
	LEFT JOIN webhooks.event_subscriptions s ON s.endpoint_id = e.id`

func (s *Store) ListEndpoints(ctx context.Context, merchantID string) ([]Endpoint, error) {
	eps := []Endpoint{}
	err := s.db.SelectContext(ctx, &eps, endpointSelect+`
		WHERE e.merchant_id = $1 GROUP BY e.id ORDER BY e.created_at`, merchantID)
	return eps, err
}

func (s *Store) SetEndpointEnabled(ctx context.Context, merchantID, endpointID string, enabled bool) (Endpoint, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE webhooks.endpoints SET enabled = $1 WHERE id = $2 AND merchant_id = $3`,
		enabled, endpointID, merchantID)
	if err != nil {
		return Endpoint{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Endpoint{}, db.ErrNotFound
	}
	var ep Endpoint
	err = s.db.GetContext(ctx, &ep, endpointSelect+` WHERE e.id = $1 GROUP BY e.id`, endpointID)
	return ep, err
}

// MatchEndpoints returns the enabled endpoints of a merchant subscribed to eventType.
func (s *Store) MatchEndpoints(ctx context.Context, merchantID, eventType string) ([]Endpoint, error) {
	eps := []Endpoint{}
	err := s.db.SelectContext(ctx, &eps, endpointSelect+`
		WHERE e.merchant_id = $1 AND e.enabled
		  AND EXISTS (SELECT 1 FROM webhooks.event_subscriptions x
		              WHERE x.endpoint_id = e.id AND x.event_type = $2)
		GROUP BY e.id ORDER BY e.created_at`, merchantID, eventType)
	return eps, err
}

// RecordEventAndDeliveries stores the event and one pending delivery per
// endpoint in a single transaction. The returned deliveries are in endpoint order.
//
// Recording an event that already exists (a redelivered broker message) keeps
// the existing rows and returns each delivery with its current attempt count,
// so the next send becomes another attempt of the same delivery.
func (s *Store) RecordEventAndDeliveries(ctx context.Context, e event.Event, body []byte, endpoints []Endpoint) ([]Delivery, error) {
	var deliveries []Delivery
	err := withTx(ctx, s.db, func(tx *sqlx.Tx) error {
		var err error
		deliveries, err = recordEvent(ctx, tx, e, body, endpoints, false)
		return err
	})
	return deliveries, err
}

// RecordEventOnce is the transactional inbox: the inbox row for (consumer,
// event ID) commits together with the event and its deliveries, so a message
// is either fully accepted or not at all.
//
// For a duplicate it records nothing new and returns only the deliveries
// still pending, so a consumer that crashed after the commit and before
// sending resumes them, while completed deliveries are not sent again.
//
// With schedule, the deliveries are durable jobs for the delivery workers
// (stage 5): they are due immediately, and a duplicate returns nothing since
// the workers own every open job.
func (s *Store) RecordEventOnce(ctx context.Context, consumer string, e event.Event, body []byte, endpoints []Endpoint, schedule bool) (deliveries []Delivery, duplicate bool, err error) {
	err = withTx(ctx, s.db, func(tx *sqlx.Tx) error {
		// The row lock taken here serialises concurrent copies of one message.
		var seen int
		if err := tx.GetContext(ctx, &seen,
			`INSERT INTO webhooks.inbox (consumer, message_id) VALUES ($1, $2)
			 ON CONFLICT (consumer, message_id) DO UPDATE
			   SET duplicates = webhooks.inbox.duplicates + 1, last_duplicate_at = now()
			 RETURNING duplicates`, consumer, e.ID); err != nil {
			return err
		}
		if duplicate = seen > 0; !duplicate {
			var err error
			deliveries, err = recordEvent(ctx, tx, e, body, endpoints, schedule)
			return err
		}
		deliveries = []Delivery{}
		if schedule {
			return nil
		}
		return tx.SelectContext(ctx, &deliveries,
			`SELECT d.id, d.event_id, $2 AS event_type, d.endpoint_id, ep.url AS endpoint_url,
			        d.merchant_id, d.status, d.attempt_count, d.created_at
			 FROM webhooks.deliveries d JOIN webhooks.endpoints ep ON ep.id = d.endpoint_id
			 WHERE d.event_id = $1 AND d.status = 'pending'
			 ORDER BY d.created_at`, e.ID, e.Type)
	})
	return deliveries, duplicate, err
}

// recordEvent stores the event and one pending delivery per endpoint. An
// event that already exists keeps its rows, and each delivery is returned
// with its current attempt count. Scheduled deliveries are due now and carry
// the trace context of ctx.
func recordEvent(ctx context.Context, tx *sqlx.Tx, e event.Event, body []byte, endpoints []Endpoint, schedule bool) ([]Delivery, error) {
	var traceparent *string
	if schedule {
		carrier := propagation.MapCarrier{}
		otel.GetTextMapPropagator().Inject(ctx, carrier)
		if tp := carrier.Get("traceparent"); tp != "" {
			traceparent = &tp
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO webhooks.events (id, merchant_id, type, occurred_at, payload)
		 VALUES ($1, $2, $3, $4, $5) ON CONFLICT (id) DO NOTHING`,
		e.ID, e.MerchantID, e.Type, e.OccurredAt, string(body)); err != nil {
		return nil, err
	}
	deliveries := make([]Delivery, len(endpoints))
	for i, ep := range endpoints {
		d := Delivery{
			EventID:     e.ID,
			EventType:   e.Type,
			EndpointID:  ep.ID,
			EndpointURL: ep.URL,
			MerchantID:  e.MerchantID,
		}
		// The no-op update makes RETURNING yield the existing row on conflict.
		if err := tx.QueryRowxContext(ctx,
			`INSERT INTO webhooks.deliveries (id, event_id, endpoint_id, merchant_id, status, next_attempt_at, traceparent)
			 VALUES ($1, $2, $3, $4, 'pending', CASE WHEN $5 THEN now() END, $6)
			 ON CONFLICT (event_id, endpoint_id) DO UPDATE SET status = webhooks.deliveries.status
			 RETURNING id, status, attempt_count, created_at`,
			id.New("dlv"), e.ID, ep.ID, e.MerchantID, schedule, traceparent).
			Scan(&d.ID, &d.Status, &d.AttemptCount, &d.CreatedAt); err != nil {
			return nil, err
		}
		deliveries[i] = d
	}
	return deliveries, nil
}

// PurgeInbox deletes inbox rows of consumer older than retention, in batches.
// A copy of a message arriving after its row is gone is no longer recognised.
func (s *Store) PurgeInbox(ctx context.Context, consumer string, retention time.Duration, batch int) (int64, error) {
	var total int64
	for {
		res, err := s.db.ExecContext(ctx,
			`DELETE FROM webhooks.inbox WHERE (consumer, message_id) IN (
			   SELECT consumer, message_id FROM webhooks.inbox
			   WHERE consumer = $1 AND received_at < now() - make_interval(secs => $2)
			   LIMIT $3)`, consumer, retention.Seconds(), batch)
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

// InboxSize returns the planner's row estimate and the on-disk size of the
// inbox table with its indexes; both are cheap enough to poll.
func (s *Store) InboxSize(ctx context.Context) (rows, bytes int64, err error) {
	var row struct {
		Rows  int64 `db:"rows"`
		Bytes int64 `db:"bytes"`
	}
	err = s.db.GetContext(ctx, &row,
		`SELECT GREATEST(reltuples, 0)::bigint AS rows, pg_total_relation_size(oid) AS bytes
		 FROM pg_class WHERE oid = 'webhooks.inbox'::regclass`)
	return row.Rows, row.Bytes, err
}

// RecordAttempt stores an attempt and updates the delivery to status.
func (s *Store) RecordAttempt(ctx context.Context, deliveryID string, a Attempt, status string) error {
	statusCode, errText := nullable(a)
	return withTx(ctx, s.db, func(tx *sqlx.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO webhooks.delivery_attempts
			   (delivery_id, attempt_number, started_at, duration_ms, status_code, error, response_body)
			 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			deliveryID, a.Number, a.StartedAt, a.DurationMS, statusCode, errText, a.ResponseBody); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`UPDATE webhooks.deliveries
			 SET status = $2, attempt_count = $3, last_status_code = $4, last_error = $5,
			     completed_at = CASE WHEN $2 = 'pending' THEN NULL ELSE now() END
			 WHERE id = $1`,
			deliveryID, status, a.Number, statusCode, errText)
		return err
	})
}

func (s *Store) ListEvents(ctx context.Context, merchantID string, limit int) ([]RecordedEvent, error) {
	events := []RecordedEvent{}
	err := s.db.SelectContext(ctx, &events,
		`SELECT id, merchant_id, type, occurred_at, payload, recorded_at
		 FROM webhooks.events WHERE merchant_id = $1
		 ORDER BY occurred_at DESC LIMIT $2`, merchantID, limit)
	return events, err
}

type DeliveryFilter struct {
	MerchantID string
	Status     string
	Limit      int
}

const deliverySelect = `
	SELECT d.id, d.event_id, ev.type AS event_type, d.endpoint_id, ep.url AS endpoint_url,
	       d.merchant_id, d.status, d.attempt_count, d.last_status_code, d.last_error,
	       d.created_at, d.completed_at, d.next_attempt_at
	FROM webhooks.deliveries d
	JOIN webhooks.events ev ON ev.id = d.event_id
	JOIN webhooks.endpoints ep ON ep.id = d.endpoint_id`

func (s *Store) ListDeliveries(ctx context.Context, f DeliveryFilter) ([]Delivery, error) {
	ds := []Delivery{}
	err := s.db.SelectContext(ctx, &ds, deliverySelect+`
		WHERE ($1 = '' OR d.merchant_id = $1) AND ($2 = '' OR d.status = $2)
		ORDER BY d.created_at DESC LIMIT $3`, f.MerchantID, f.Status, f.Limit)
	return ds, err
}

func (s *Store) GetDelivery(ctx context.Context, merchantID, deliveryID string) (Delivery, error) {
	var d Delivery
	err := s.db.GetContext(ctx, &d, deliverySelect+` WHERE d.id = $1 AND d.merchant_id = $2`, deliveryID, merchantID)
	if db.IsNoRows(err) {
		return Delivery{}, db.ErrNotFound
	}
	if err != nil {
		return Delivery{}, err
	}
	d.Attempts = []Attempt{}
	err = s.db.SelectContext(ctx, &d.Attempts,
		`SELECT attempt_number, started_at, duration_ms, COALESCE(status_code, 0) AS status_code,
		        COALESCE(error, '') AS error, COALESCE(response_body, '') AS response_body
		 FROM webhooks.delivery_attempts WHERE delivery_id = $1 ORDER BY attempt_number`, deliveryID)
	return d, err
}
