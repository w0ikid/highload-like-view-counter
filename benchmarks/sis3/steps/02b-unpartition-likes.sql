-- Step 2b: undo step 2. Measured: read RPS fell ~60%. liked_by_me filters by
-- user_id, which is not the partition key; 20 random posts hit ~13 of 16
-- partitions, so one index scan became ~13 (39 buffers instead of 3) and
-- planning time doubled. Writes did not improve. On one node with a table
-- that fits in RAM, hash partitioning only costs. It pays off when the key of
-- every hot query is the partition key, or as preparation for sharding.
\set ON_ERROR_STOP on
BEGIN;
CREATE TABLE likes_plain (
    post_id bigint NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    user_id bigint NOT NULL CHECK (user_id > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (post_id, user_id)
);
INSERT INTO likes_plain SELECT post_id, user_id, created_at FROM likes;
DROP TABLE likes;
ALTER TABLE likes_plain RENAME TO likes;
ALTER INDEX likes_plain_pkey RENAME TO likes_pkey;
CREATE INDEX likes_user_post_idx ON likes(user_id, post_id);
COMMIT;
VACUUM ANALYZE likes;
SELECT pg_stat_reset();
