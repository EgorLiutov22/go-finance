-- +goose Up
-- Version of a user's report data. Incremented in the same transaction as every
-- write that changes the report; used as part of the Redis cache key.
CREATE TABLE IF NOT EXISTS report_versions (
    user_id BIGINT PRIMARY KEY,
    version BIGINT NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE IF EXISTS report_versions;
