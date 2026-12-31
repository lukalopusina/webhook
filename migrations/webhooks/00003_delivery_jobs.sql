-- +goose Up
-- Durable delivery jobs (stage 5 and later). A delivery row is the job:
-- workers claim rows whose next_attempt_at is due. Claiming sets lease_owner
-- and moves next_attempt_at to the lease expiry, so a job whose worker died
-- becomes due again by itself. Earlier stages leave next_attempt_at NULL.
ALTER TABLE webhooks.deliveries
    ADD COLUMN next_attempt_at timestamptz,
    ADD COLUMN lease_owner     text,
    -- attempt_count at the last manual replay; the retry budget counts from here.
    ADD COLUMN attempts_base   integer NOT NULL DEFAULT 0,
    -- W3C trace context of the dispatcher, so worker attempts join the event's trace.
    ADD COLUMN traceparent     text;

ALTER TABLE webhooks.deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE webhooks.deliveries ADD CONSTRAINT deliveries_status_check
    CHECK (status IN ('pending', 'retrying', 'succeeded', 'failed'));

CREATE INDEX deliveries_due_idx ON webhooks.deliveries (next_attempt_at)
    WHERE status IN ('pending', 'retrying');
CREATE INDEX deliveries_completed_idx ON webhooks.deliveries (completed_at)
    WHERE completed_at IS NOT NULL;

-- +goose Down
UPDATE webhooks.deliveries SET status = 'pending' WHERE status = 'retrying';
DROP INDEX webhooks.deliveries_completed_idx;
DROP INDEX webhooks.deliveries_due_idx;
ALTER TABLE webhooks.deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE webhooks.deliveries ADD CONSTRAINT deliveries_status_check
    CHECK (status IN ('pending', 'succeeded', 'failed'));
ALTER TABLE webhooks.deliveries
    DROP COLUMN traceparent,
    DROP COLUMN attempts_base,
    DROP COLUMN lease_owner,
    DROP COLUMN next_attempt_at;
