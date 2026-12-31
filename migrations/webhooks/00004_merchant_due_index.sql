-- +goose Up
-- Per-merchant job lookups for tenant isolation (stage 6): each merchant's
-- oldest due jobs and its jobs in flight.
CREATE INDEX deliveries_merchant_due_idx ON webhooks.deliveries (merchant_id, next_attempt_at)
    WHERE status IN ('pending', 'retrying');

-- +goose Down
DROP INDEX webhooks.deliveries_merchant_due_idx;
