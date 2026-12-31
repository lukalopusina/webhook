-- +goose Up
-- Transactional outbox (stage 3 and later): the API inserts the event in the
-- same transaction as the order change; outbox-relay publishes it to NATS.
-- Stays empty in the stages that do not use it.
CREATE TABLE commerce.outbox (
    seq          bigserial PRIMARY KEY,           -- publication order
    event_id     text NOT NULL UNIQUE,
    subject      text NOT NULL,                   -- NATS subject
    payload      json NOT NULL,                   -- event as published (json keeps the exact bytes)
    headers      jsonb NOT NULL DEFAULT '{}',     -- trace context (traceparent) of the API request
    created_at   timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);

-- The relay's work queue: only unpublished rows, in order.
CREATE INDEX outbox_unpublished_idx ON commerce.outbox (seq) WHERE published_at IS NULL;
-- Retention cleanup of published rows.
CREATE INDEX outbox_published_at_idx ON commerce.outbox (published_at) WHERE published_at IS NOT NULL;

-- +goose Down
DROP TABLE commerce.outbox;
