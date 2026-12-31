-- +goose Up
-- Owned by the webhook side: endpoints, subscriptions, recorded events,
-- deliveries, and attempts. Applied after the commerce set because endpoints
-- reference commerce.merchants.
CREATE SCHEMA webhooks;

CREATE TABLE webhooks.endpoints (
    id          text PRIMARY KEY,
    merchant_id text NOT NULL REFERENCES commerce.merchants (id),
    url         text NOT NULL,
    description text NOT NULL DEFAULT '',
    secret      text NOT NULL,
    enabled     boolean NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX endpoints_merchant_idx ON webhooks.endpoints (merchant_id);

CREATE TABLE webhooks.event_subscriptions (
    endpoint_id text NOT NULL REFERENCES webhooks.endpoints (id) ON DELETE CASCADE,
    event_type  text NOT NULL,
    PRIMARY KEY (endpoint_id, event_type)
);

CREATE TABLE webhooks.events (
    id          text PRIMARY KEY,
    merchant_id text NOT NULL,
    type        text NOT NULL,
    occurred_at timestamptz NOT NULL,
    payload     jsonb NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX events_merchant_occurred_idx ON webhooks.events (merchant_id, occurred_at DESC);

CREATE TABLE webhooks.deliveries (
    id               text PRIMARY KEY,
    event_id         text NOT NULL REFERENCES webhooks.events (id),
    endpoint_id      text NOT NULL REFERENCES webhooks.endpoints (id),
    merchant_id      text NOT NULL,
    status           text NOT NULL CHECK (status IN ('pending', 'succeeded', 'failed')),
    attempt_count    integer NOT NULL DEFAULT 0,
    last_status_code integer,
    last_error       text,
    created_at       timestamptz NOT NULL DEFAULT now(),
    completed_at     timestamptz,
    UNIQUE (event_id, endpoint_id)
);

CREATE INDEX deliveries_merchant_created_idx ON webhooks.deliveries (merchant_id, created_at DESC);
CREATE INDEX deliveries_created_idx ON webhooks.deliveries (created_at DESC);

CREATE TABLE webhooks.delivery_attempts (
    delivery_id    text NOT NULL REFERENCES webhooks.deliveries (id),
    attempt_number integer NOT NULL,
    started_at     timestamptz NOT NULL,
    duration_ms    double precision NOT NULL,
    status_code    integer,
    error          text,
    response_body  text,
    PRIMARY KEY (delivery_id, attempt_number)
);

-- +goose Down
DROP SCHEMA webhooks CASCADE;
