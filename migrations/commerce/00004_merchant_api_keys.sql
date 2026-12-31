-- +goose Up
-- SHA-256 of the merchant's API key. The key itself is shown once, when it is
-- issued, and never stored. NULL: no key issued, only the operator token
-- reaches the merchant's routes (merchants created before this migration).
ALTER TABLE commerce.merchants ADD COLUMN api_key_hash bytea UNIQUE;

-- +goose Down
ALTER TABLE commerce.merchants DROP COLUMN api_key_hash;
