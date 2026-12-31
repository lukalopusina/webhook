-- +goose Up
-- Owned by commerce-api: merchants and their orders.
CREATE SCHEMA commerce;

CREATE TABLE commerce.merchants (
    id         text PRIMARY KEY,
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE commerce.orders (
    id           text PRIMARY KEY,
    merchant_id  text NOT NULL REFERENCES commerce.merchants (id),
    status       text NOT NULL,
    amount_cents bigint NOT NULL CHECK (amount_cents >= 0),
    currency     char(3) NOT NULL,
    version      integer NOT NULL DEFAULT 1,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX orders_merchant_created_idx ON commerce.orders (merchant_id, created_at DESC);

-- +goose Down
DROP SCHEMA commerce CASCADE;
