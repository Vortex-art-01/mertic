-- +goose Up
-- Идентификаторы пакетов, приращения которых уже прибавлены к счётчикам.
CREATE TABLE IF NOT EXISTS applied_batches
(
    id         text PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS applied_batches_applied_at_idx ON applied_batches (applied_at);


-- +goose Down
DROP TABLE IF EXISTS applied_batches;
