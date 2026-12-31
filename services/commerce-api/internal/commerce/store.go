// Package commerce is the minimal business domain: merchants and orders whose
// state changes produce webhook events.
package commerce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/id"
)

var ErrUnknownAction = errors.New("unknown order action")

// InvalidTransitionError reports an action that the order's current status does not allow.
type InvalidTransitionError struct {
	Action string
	Status string
}

func (e *InvalidTransitionError) Error() string {
	return fmt.Sprintf("cannot %s an order in status %q", e.Action, e.Status)
}

type Merchant struct {
	ID        string    `db:"id" json:"id"`
	Name      string    `db:"name" json:"name"`
	CreatedAt time.Time `db:"created_at" json:"created_at"`
	// APIKeyHash is the SHA-256 of the merchant's API key; nil if none was issued.
	APIKeyHash []byte `db:"api_key_hash" json:"-"`
}

type Order struct {
	ID          string    `db:"id" json:"id"`
	MerchantID  string    `db:"merchant_id" json:"merchant_id"`
	Status      string    `db:"status" json:"status"`
	AmountCents int64     `db:"amount_cents" json:"amount_cents"`
	Currency    string    `db:"currency" json:"currency"`
	Version     int       `db:"version" json:"version"`
	CreatedAt   time.Time `db:"created_at" json:"created_at"`
	UpdatedAt   time.Time `db:"updated_at" json:"updated_at"`
}

type transition struct {
	from  []string
	to    string
	event string
}

// Order lifecycle. Each action maps to exactly one webhook event type.
var transitions = map[string]transition{
	"pay":          {from: []string{"created", "payment_failed"}, to: "paid", event: event.PaymentCompleted},
	"fail-payment": {from: []string{"created", "payment_failed"}, to: "payment_failed", event: event.PaymentFailed},
	"cancel":       {from: []string{"created", "payment_failed"}, to: "cancelled", event: event.OrderCancelled},
	"refund":       {from: []string{"paid"}, to: "refunded", event: event.PaymentRefunded},
	"ship":         {from: []string{"paid"}, to: "shipped", event: event.ShipmentDispatched},
	"deliver":      {from: []string{"shipped"}, to: "delivered", event: event.ShipmentDelivered},
}

// Actions returns the actions allowed from each order status.
func Actions() map[string][]string {
	out := map[string][]string{}
	for action, t := range transitions {
		for _, from := range t.from {
			out[from] = append(out[from], action)
		}
	}
	return out
}

// EventWriter persists the event of an order change in the transaction of
// that change: the transactional outbox.
type EventWriter interface {
	WriteEvent(ctx context.Context, tx *sqlx.Tx, e event.Event) error
}

type Store struct {
	db     *sqlx.DB
	events EventWriter
}

// NewStore returns a store. With events nil (stages 1 and 2), order changes
// are single statements and their events are handed off after commit.
func NewStore(db *sqlx.DB, events EventWriter) *Store { return &Store{db: db, events: events} }

// change runs an order change. With an EventWriter, the change and its event
// commit in one transaction: either both exist or neither does.
func (s *Store) change(ctx context.Context, fn func(q sqlx.QueryerContext) (Order, event.Event, error)) (Order, event.Event, error) {
	if s.events == nil {
		return fn(s.db)
	}
	tx, err := s.db.BeginTxx(ctx, nil)
	if err != nil {
		return Order{}, event.Event{}, err
	}
	defer func() { _ = tx.Rollback() }()
	o, e, err := fn(tx)
	if err != nil {
		return Order{}, event.Event{}, err
	}
	if err := s.events.WriteEvent(ctx, tx, e); err != nil {
		return Order{}, event.Event{}, fmt.Errorf("write event to outbox: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Order{}, event.Event{}, err
	}
	return o, e, nil
}

const merchantColumns = `id, name, created_at, api_key_hash`

func (s *Store) CreateMerchant(ctx context.Context, name string, apiKeyHash []byte) (Merchant, error) {
	var m Merchant
	err := s.db.GetContext(ctx, &m,
		`INSERT INTO commerce.merchants (id, name, api_key_hash) VALUES ($1, $2, $3) RETURNING `+merchantColumns,
		id.New("mer"), name, apiKeyHash)
	return m, err
}

func (s *Store) ListMerchants(ctx context.Context) ([]Merchant, error) {
	ms := []Merchant{}
	err := s.db.SelectContext(ctx, &ms, `SELECT `+merchantColumns+` FROM commerce.merchants ORDER BY created_at`)
	return ms, err
}

func (s *Store) GetMerchant(ctx context.Context, merchantID string) (Merchant, error) {
	var m Merchant
	err := s.db.GetContext(ctx, &m, `SELECT `+merchantColumns+` FROM commerce.merchants WHERE id = $1`, merchantID)
	if db.IsNoRows(err) {
		return m, db.ErrNotFound
	}
	return m, err
}

// SetAPIKeyHash replaces the merchant's API key; the previous key stops working.
func (s *Store) SetAPIKeyHash(ctx context.Context, merchantID string, apiKeyHash []byte) error {
	res, err := s.db.ExecContext(ctx, `UPDATE commerce.merchants SET api_key_hash = $2 WHERE id = $1`, merchantID, apiKeyHash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return db.ErrNotFound
	}
	return nil
}

const orderColumns = `id, merchant_id, status, amount_cents, currency, version, created_at, updated_at`

func (s *Store) CreateOrder(ctx context.Context, merchantID string, amountCents int64, currency string) (Order, event.Event, error) {
	return s.change(ctx, func(q sqlx.QueryerContext) (Order, event.Event, error) {
		var o Order
		err := sqlx.GetContext(ctx, q, &o,
			`INSERT INTO commerce.orders (id, merchant_id, status, amount_cents, currency)
			 VALUES ($1, $2, 'created', $3, $4)
			 RETURNING `+orderColumns,
			id.New("ord"), merchantID, amountCents, currency)
		if err != nil {
			return Order{}, event.Event{}, err
		}
		return o, orderEvent(event.OrderCreated, o), nil
	})
}

func (s *Store) ListOrders(ctx context.Context, merchantID string, limit int) ([]Order, error) {
	orders := []Order{}
	err := s.db.SelectContext(ctx, &orders,
		`SELECT `+orderColumns+` FROM commerce.orders
		 WHERE merchant_id = $1 ORDER BY created_at DESC LIMIT $2`, merchantID, limit)
	return orders, err
}

// Transition applies action to the order and returns the event it produces.
// The status guard in the UPDATE makes concurrent transitions safe.
func (s *Store) Transition(ctx context.Context, merchantID, orderID, action string) (Order, event.Event, error) {
	t, ok := transitions[action]
	if !ok {
		return Order{}, event.Event{}, ErrUnknownAction
	}
	return s.change(ctx, func(q sqlx.QueryerContext) (Order, event.Event, error) {
		var o Order
		err := sqlx.GetContext(ctx, q, &o,
			`UPDATE commerce.orders
			 SET status = $1, version = version + 1, updated_at = now()
			 WHERE id = $2 AND merchant_id = $3 AND status = ANY($4)
			 RETURNING `+orderColumns,
			t.to, orderID, merchantID, t.from)
		if db.IsNoRows(err) {
			var status string
			err := sqlx.GetContext(ctx, q, &status,
				`SELECT status FROM commerce.orders WHERE id = $1 AND merchant_id = $2`, orderID, merchantID)
			if db.IsNoRows(err) {
				return Order{}, event.Event{}, db.ErrNotFound
			}
			if err != nil {
				return Order{}, event.Event{}, err
			}
			return Order{}, event.Event{}, &InvalidTransitionError{Action: action, Status: status}
		}
		if err != nil {
			return Order{}, event.Event{}, err
		}
		return o, orderEvent(t.event, o), nil
	})
}

func orderEvent(eventType string, o Order) event.Event {
	data, _ := json.Marshal(map[string]any{
		"order_id":     o.ID,
		"status":       o.Status,
		"amount_cents": o.AmountCents,
		"currency":     o.Currency,
	})
	return event.Event{
		ID:         id.New("evt"),
		Type:       eventType,
		MerchantID: o.MerchantID,
		OccurredAt: o.UpdatedAt.UTC(),
		Sequence:   o.Version,
		Data:       data,
	}
}
