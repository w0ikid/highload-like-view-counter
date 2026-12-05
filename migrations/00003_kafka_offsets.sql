-- +goose Up
-- Kafka consumer progress stored in the same transaction as the counter
-- update: a redelivered message (offset < next_offset) is skipped, which makes
-- the consumer effectively exactly-once on top of at-least-once delivery.
CREATE TABLE kafka_offsets (
    topic text NOT NULL,
    partition integer NOT NULL CHECK (partition >= 0),
    next_offset bigint NOT NULL CHECK (next_offset >= 0),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (topic, partition)
);

-- +goose Down
DROP TABLE kafka_offsets;
