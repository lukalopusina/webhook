// Package outbox implements the transactional outbox in commerce.outbox. The
// API inserts an event in the same transaction as the business change, so the
// event exists exactly when the change does; outbox-relay claims unpublished
// rows, publishes them to NATS, and marks them as published.
package outbox

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jmoiron/sqlx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/event"
)

// Channel is the PostgreSQL NOTIFY channel that wakes the relay when
// OUTBOX_NOTIFY is enabled.
const Channel = "commerce_outbox"

// Record is one outbox row.
type Record struct {
	Seq       int64     `db:"seq"`
	EventID   string    `db:"event_id"`
	Subject   string    `db:"subject"`
	Payload   []byte    `db:"payload"`
	Headers   Headers   `db:"headers"`
	CreatedAt time.Time `db:"created_at"`
}

// Headers carries the trace context of the request that wrote the event.
type Headers map[string]string

func (h *Headers) Scan(src any) error {
	switch v := src.(type) {
	case []byte:
		return json.Unmarshal(v, h)
	case string:
		return json.Unmarshal([]byte(v), h)
	case nil:
		*h = nil
		return nil
	default:
		return fmt.Errorf("outbox.Headers: cannot scan %T", src)
	}
}

func (h Headers) Value() (driver.Value, error) {
	if h == nil {
		return "{}", nil
	}
	b, err := json.Marshal(h)
	return string(b), err
}

// Context returns ctx carrying the stored trace context, so the relay's
// publish span joins the trace of the API request.
func (r Record) Context(ctx context.Context) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(r.Headers))
}

// Insert writes e to the outbox inside tx, together with the trace context of
// ctx. With notify, PostgreSQL wakes listening relays when tx commits.
func Insert(ctx context.Context, tx *sqlx.Tx, e event.Event, notify bool) error {
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	h := Headers{}
	otel.GetTextMapPropagator().Inject(ctx, propagation.MapCarrier(h))
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO commerce.outbox (event_id, subject, payload, headers) VALUES ($1, $2, $3, $4)`,
		e.ID, broker.Subject(e), string(payload), h); err != nil {
		return err
	}
	if notify {
		_, err = tx.ExecContext(ctx, `SELECT pg_notify($1, '')`, Channel)
	}
	return err
}

// Claim locks up to limit unpublished records, oldest first. SKIP LOCKED lets
// several relays work in parallel without publishing the same row twice; the
// locks are held until tx ends.
func Claim(ctx context.Context, tx *sqlx.Tx, limit int) ([]Record, error) {
	recs := []Record{}
	err := tx.SelectContext(ctx, &recs,
		`SELECT seq, event_id, subject, payload, headers, created_at
		 FROM commerce.outbox
		 WHERE published_at IS NULL
		 ORDER BY seq
		 LIMIT $1
		 FOR UPDATE SKIP LOCKED`, limit)
	return recs, err
}

// MarkPublished records that the broker acknowledged the given rows.
// published_at is the time of this statement, after the acknowledgment,
// not the start of the relay's transaction (which precedes publishing).
func MarkPublished(ctx context.Context, tx *sqlx.Tx, seqs []int64) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE commerce.outbox SET published_at = clock_timestamp() WHERE seq = ANY($1)`, seqs)
	return err
}

// Purge deletes rows published more than retention ago, in batches so that
// no single statement holds locks for long. It returns the number deleted.
func Purge(ctx context.Context, db *sqlx.DB, retention time.Duration, batch int) (int64, error) {
	var total int64
	for {
		res, err := db.ExecContext(ctx,
			`DELETE FROM commerce.outbox WHERE seq IN (
			   SELECT seq FROM commerce.outbox
			   WHERE published_at IS NOT NULL AND published_at < now() - make_interval(secs => $1)
			   LIMIT $2)`, retention.Seconds(), batch)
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

// Backlog is the number of unpublished rows and the age of the oldest one.
func Backlog(ctx context.Context, db *sqlx.DB) (pending int64, oldestAge time.Duration, err error) {
	var row struct {
		Pending int64   `db:"pending"`
		Oldest  float64 `db:"oldest"`
	}
	err = db.GetContext(ctx, &row,
		`SELECT count(*) AS pending,
		        COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)), 0)::float8 AS oldest
		 FROM commerce.outbox WHERE published_at IS NULL`)
	return row.Pending, time.Duration(row.Oldest * float64(time.Second)), err
}

// Listen keeps a dedicated connection LISTENing on Channel and signals the
// returned channel on every notification, reconnecting after errors.
// Signals coalesce: one pending wake-up covers any number of commits.
func Listen(ctx context.Context, url string, log *zap.Logger) <-chan struct{} {
	wake := make(chan struct{}, 1)
	go func() {
		for ctx.Err() == nil {
			err := listen(ctx, url, wake)
			if ctx.Err() != nil {
				return
			}
			log.Warn("outbox listen; reconnecting", zap.Error(err))
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	return wake
}

func listen(ctx context.Context, url string, wake chan<- struct{}) error {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+Channel); err != nil {
		return err
	}
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}
