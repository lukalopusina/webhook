package live

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jmoiron/sqlx"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
)

// Repeater publishes an event that was already processed once more, to show
// what the inbox does with it.
type Repeater struct {
	DB      *sqlx.DB
	Publish func(ctx context.Context, msg *nats.Msg) error // nil in the stages without an inbox
}

// Publisher publishes to JetStream.
func Publisher(js jetstream.JetStream) func(context.Context, *nats.Msg) error {
	return func(ctx context.Context, msg *nats.Msg) error {
		_, err := js.PublishMsg(ctx, msg)
		return err
	}
}

// Repeat publishes the newest event in the inbox whose deliveries are all
// finished, and returns its ID.
func (r *Repeater) Repeat(ctx context.Context) (string, error) {
	if r == nil || r.Publish == nil {
		return "", httpx.NewError(http.StatusNotFound, "no_inbox", "this stage has no inbox")
	}
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	var payload string
	err := r.DB.GetContext(ctx, &payload, `
		SELECT ev.payload::text
		FROM webhooks.inbox i JOIN webhooks.events ev ON ev.id = i.message_id
		WHERE i.consumer = $1
		  AND EXISTS (SELECT 1 FROM webhooks.deliveries d WHERE d.event_id = ev.id)
		  AND NOT EXISTS (SELECT 1 FROM webhooks.deliveries d WHERE d.event_id = ev.id AND d.status IN ('pending', 'retrying'))
		ORDER BY i.received_at DESC LIMIT 1`, broker.Consumer)
	if errors.Is(err, sql.ErrNoRows) {
		return "", httpx.NewError(http.StatusConflict, "no_event", "no processed event yet: create an order first")
	}
	if err != nil {
		return "", fmt.Errorf("find an event to repeat: %w", err)
	}
	msg, id, err := repeatedMessage([]byte(payload))
	if err != nil {
		return "", err
	}
	if err := r.Publish(ctx, msg); err != nil {
		return "", httpx.NewError(http.StatusServiceUnavailable, "nats_unavailable", "NATS does not answer")
	}
	return id, nil
}

// repeatedMessage has no Nats-Msg-Id header, unlike the messages of the relay.
// With it NATS would drop a copy that comes within its deduplication window,
// and the copy would never reach the inbox.
func repeatedMessage(payload []byte) (*nats.Msg, string, error) {
	var e event.Event
	if err := json.Unmarshal(payload, &e); err != nil {
		return nil, "", fmt.Errorf("stored event: %w", err)
	}
	return &nats.Msg{Subject: broker.Subject(e), Data: payload}, e.ID, nil
}
