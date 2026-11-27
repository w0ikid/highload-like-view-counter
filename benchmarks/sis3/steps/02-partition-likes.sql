-- Step 2: HASH-partition likes by post_id (16 partitions).
-- Every like query filters on post_id, so the planner prunes to one partition.
-- Gains to look for: smaller per-partition B-trees (fewer levels / more cache
-- hits), autovacuum works on 1/16 of the table at a time. Point lookups on a
-- single node will NOT get much faster; that is an expected result to report.
\set ON_ERROR_STOP on
BEGIN;
CREATE TABLE likes_part (
    post_id bigint NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    user_id bigint NOT NULL CHECK (user_id > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (post_id, user_id)
) PARTITION BY HASH (post_id);
-- Keep the user-side index (step 1b): it serves liked_by_me.
CREATE INDEX likes_part_user_post_idx ON likes_part(user_id, post_id);
SELECT format('CREATE TABLE likes_p%s PARTITION OF likes_part FOR VALUES WITH (MODULUS 16, REMAINDER %s)', i, i)
FROM generate_series(0, 15) i \gexec
INSERT INTO likes_part SELECT post_id, user_id, created_at FROM likes;
ALTER TABLE likes RENAME TO likes_old;
ALTER TABLE likes_part RENAME TO likes;
DROP TABLE likes_old;
COMMIT;
ANALYZE likes;
SELECT pg_stat_reset();
