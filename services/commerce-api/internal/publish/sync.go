package publish

import (
	"context"
	"encoding/json"

	"github.com/lukalopusina/webhook-platform/platform/delivery"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/mode"
)

// Sync is the stage 1 baseline: the API request delivers every webhook itself
// and returns only when all matching endpoints have answered or timed out.
// Endpoints are called in parallel, so the request waits for the slowest one.
// There are no retries; a failed attempt is final.
type Sync struct {
	deliverer *delivery.Deliverer
}

func (p *Sync) Publish(ctx context.Context, e event.Event) (res Result, err error) {
	res = Result{Mode: mode.Sync, EventID: e.ID, Status: StatusDelivered, Deliveries: []delivery.Outcome{}}
	done := begin(ctx, mode.Sync, e)
	defer func() { res.DurationMS = done(err) }()

	body, err := json.Marshal(e)
	if err != nil {
		return res, err
	}
	deliveries, err := p.deliverer.Deliver(ctx, e, body)
	if err != nil {
		return res, err
	}
	res.Deliveries = deliveries
	return res, nil
}
