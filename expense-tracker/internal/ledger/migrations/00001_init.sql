-- +goose Up
CREATE TABLE IF NOT EXISTS budgets (
    user_id     BIGINT      NOT NULL,
    category    TEXT        NOT NULL,
    limit_cents BIGINT      NOT NULL CHECK (limit_cents > 0),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, category)
);

CREATE TABLE IF NOT EXISTS transactions (
    id           BIGSERIAL   PRIMARY KEY,
    user_id      BIGINT      NOT NULL,
    amount_cents BIGINT      NOT NULL CHECK (amount_cents > 0),
    category     TEXT        NOT NULL,
    description  TEXT        NOT NULL DEFAULT '',
    occurred_on  DATE        NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_transactions_user_date ON transactions (user_id, occurred_on);
CREATE INDEX IF NOT EXISTS idx_transactions_user_category_date ON transactions (user_id, category, occurred_on);

-- +goose Down
DROP TABLE IF EXISTS transactions;
DROP TABLE IF EXISTS budgets;
