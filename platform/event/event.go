// Package event defines the business events that merchants can subscribe to.
package event

import (
	"encoding/json"
	"slices"
	"time"
)

const (
	OrderCreated       = "order.created"
	OrderCancelled     = "order.cancelled"
	PaymentCompleted   = "payment.completed"
	PaymentFailed      = "payment.failed"
	PaymentRefunded    = "payment.refunded"
	ShipmentDispatched = "shipment.dispatched"
	ShipmentDelivered  = "shipment.delivered"
)

var Types = []string{
	OrderCreated,
	OrderCancelled,
	PaymentCompleted,
	PaymentFailed,
	PaymentRefunded,
	ShipmentDispatched,
	ShipmentDelivered,
}

func IsKnownType(t string) bool { return slices.Contains(Types, t) }

// Event is immutable once created. Sequence increases per resource (for
// example per order), so receivers can discard stale updates when deliveries
// arrive out of order.
type Event struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	MerchantID string          `json:"merchant_id"`
	OccurredAt time.Time       `json:"occurred_at"`
	Sequence   int             `json:"sequence"`
	Data       json.RawMessage `json:"data"`
}
