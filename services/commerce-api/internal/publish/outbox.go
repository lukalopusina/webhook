package publish

import (
	"context"

	"github.com/jmoiron/sqlx"

	"github.com/lukalopusina/webhook-platform/platform/delivery"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/outbox"
)

// Outbox is stage 3: the commerce store calls WriteEvent inside the order's
// transaction, so the event commits together with the change; outbox-relay
// publishes it to JetStream afterwards. A crash or a broker outage after the
// commit no longer loses the event, it only delays it.
//
// The hand-off metrics (webhook.publish.duration and the published and error
// counters) measure the outbox insert, the work this mode adds to the request.
type Outbox struct {
	mode   string
	notify bool
}

func (p *Outbox) WriteEvent(ctx context.Context, tx *sqlx.Tx, e event.Event) (err error) {
	done := begin(ctx, p.mode, e)
	defer func() { done(err) }()
	return outbox.Insert(ctx, tx, e, p.notify)
}

// Publish runs after the commit; the event is already stored.
func (p *Outbox) Publish(_ context.Context, e event.Event) (Result, error) {
	return Result{Mode: p.mode, EventID: e.ID, Status: StatusStored, Deliveries: []delivery.Outcome{}}, nil
}
