-- Step 3: counter_flush_log grows forever (one row per flushed batch, nothing
-- deletes it). Goal: daily partitions, retention = DROP old partition (instant,
-- no vacuum) instead of a huge DELETE.
--
-- Problem: a partitioned table's primary key must contain the partition key.
-- Partitioning by applied_at would make the key (batch_id, applied_at), and
-- ON CONFLICT (batch_id) could no longer catch a replayed batch.
-- Fix: make batch_id time-ordered (UUIDv7) and range-partition on batch_id
-- itself. The key stays batch_id, idempotency is kept.
-- Requires one code line in internal/infrastructure/redis/views.go:
--     uuid.NewString()  ->  uuid.Must(uuid.NewV7()).String()
-- Side gain: v7 inserts go to the right edge of the B-tree instead of random
-- pages (random v4 keys cause page splits and cache misses).
--
-- uuid_v7_floor(ts) builds the smallest UUIDv7 for a timestamp (48-bit ms prefix).
\set ON_ERROR_STOP on
CREATE OR REPLACE FUNCTION uuid_v7_floor(ts timestamptz) RETURNS uuid LANGUAGE sql IMMUTABLE AS $$
  SELECT (lpad(to_hex((extract(epoch FROM ts) * 1000)::bigint), 12, '0') || '70008000000000000000')::uuid
$$;
BEGIN;
CREATE TABLE counter_flush_log_part (
    batch_id uuid PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
) PARTITION BY RANGE (batch_id);
-- Old v4 rows cannot be placed by time; keep them in a legacy partition that
-- is dropped once its retention period has passed.
CREATE TABLE counter_flush_log_legacy PARTITION OF counter_flush_log_part DEFAULT;
SELECT format('CREATE TABLE counter_flush_log_%s PARTITION OF counter_flush_log_part FOR VALUES FROM (%L) TO (%L)',
              to_char(d, 'YYYYMMDD'), uuid_v7_floor(d), uuid_v7_floor(d + interval '1 day'))
FROM generate_series(date_trunc('day', now()), date_trunc('day', now()) + interval '7 days', interval '1 day') d \gexec
-- Copy after the day partitions exist, otherwise creating them would fail
-- on rows already sitting in the DEFAULT partition.
INSERT INTO counter_flush_log_part SELECT * FROM counter_flush_log;
ALTER TABLE counter_flush_log RENAME TO counter_flush_log_old;
ALTER TABLE counter_flush_log_part RENAME TO counter_flush_log;
DROP TABLE counter_flush_log_old;
COMMIT;
-- Retention later:  DROP TABLE counter_flush_log_20261101;  (needs a job that
-- also creates tomorrow's partition, e.g. pg_partman or the worker).
