-- +goose Up
-- now() is the start of the transaction, so created_at would include the
-- time the order change took before the outbox insert. clock_timestamp() is
-- the time of the insert itself, the last statement before the commit, which
-- makes published_at - created_at the publication delay on one clock.
ALTER TABLE commerce.outbox ALTER COLUMN created_at SET DEFAULT clock_timestamp();

-- +goose Down
ALTER TABLE commerce.outbox ALTER COLUMN created_at SET DEFAULT now();
