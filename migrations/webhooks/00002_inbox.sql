-- +goose Up
-- Transactional inbox (stage 4 and later). A row means the consumer has
-- durably accepted the message: it is inserted in the same transaction as the
-- recorded event and its deliveries. Duplicates are counted, not stored.
CREATE TABLE webhooks.inbox (
    consumer          text NOT NULL,
    message_id        text NOT NULL,
    received_at       timestamptz NOT NULL DEFAULT now(),
    duplicates        integer NOT NULL DEFAULT 0,
    last_duplicate_at timestamptz,
    PRIMARY KEY (consumer, message_id)
);

CREATE INDEX inbox_received_at_idx ON webhooks.inbox (received_at);

-- +goose Down
DROP TABLE webhooks.inbox;
