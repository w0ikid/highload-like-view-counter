-- EXPLAIN (ANALYZE, BUFFERS) of every hot query, with the SQL copied from
-- internal/infrastructure/postgres/counter/repository.go.
-- Writes run inside BEGIN ... ROLLBACK so the data set does not change.
\set ON_ERROR_STOP on
\if :{?posts} \else \set posts 1000000 \endif
SELECT setseed(0.42);
SELECT '{' || string_agg(id::text, ',') || '}' AS ids
FROM (SELECT DISTINCT (random() * (:posts - 1))::bigint + 1 AS id FROM generate_series(1, 40) LIMIT 20) s \gset
SELECT post_id AS one FROM likes LIMIT 1 \gset
\echo ids = :ids

\echo '### Q1 GetCounters, original EXISTS form (read, 20 posts, liked_by_me for user 1)'
EXPLAIN (ANALYZE, BUFFERS, SETTINGS)
SELECT c.post_id, c.likes_count, c.views_count,
       EXISTS(SELECT 1 FROM likes l WHERE l.post_id = c.post_id AND l.user_id = 1)
FROM post_counters c WHERE c.post_id = ANY(:'ids'::bigint[]);

\echo '### Q1b GetCounters, rewritten (step 1c): one bounded scan of the user index'
EXPLAIN (ANALYZE, BUFFERS)
SELECT c.post_id, c.likes_count, c.views_count,
       c.post_id = ANY(ARRAY(SELECT l.post_id FROM likes l WHERE l.user_id = 1 AND l.post_id = ANY(:'ids'::bigint[])))
FROM post_counters c WHERE c.post_id = ANY(:'ids'::bigint[]);

\echo '### Q2 RequirePosts (every views request)'
EXPLAIN (ANALYZE, BUFFERS)
SELECT count(*) FROM posts WHERE id = ANY(:'ids'::bigint[]);

\echo '### Q3 SetLike (lock counter row, insert like, bump counter)'
BEGIN;
EXPLAIN (ANALYZE, BUFFERS) SELECT post_id FROM post_counters WHERE post_id = :one FOR UPDATE;
EXPLAIN (ANALYZE, BUFFERS) INSERT INTO likes(post_id, user_id) VALUES (:one, 999999999) ON CONFLICT DO NOTHING;
EXPLAIN (ANALYZE, BUFFERS) UPDATE post_counters SET likes_count = likes_count + 1 WHERE post_id = :one;
ROLLBACK;

\echo '### Q4 ApplyBatch, current form: one UPDATE per post'
BEGIN;
EXPLAIN (ANALYZE, BUFFERS) INSERT INTO counter_flush_log(batch_id) VALUES (gen_random_uuid()) ON CONFLICT DO NOTHING;
EXPLAIN (ANALYZE, BUFFERS) UPDATE post_counters SET views_count = views_count + 3 WHERE post_id = :one;
ROLLBACK;

\echo '### Q4b ApplyBatch, proposed form: one UPDATE for the whole batch'
BEGIN;
EXPLAIN (ANALYZE, BUFFERS)
UPDATE post_counters c SET views_count = c.views_count + d.delta
FROM unnest(:'ids'::bigint[], array_fill(3::bigint, ARRAY[20])) AS d(post_id, delta)
WHERE c.post_id = d.post_id;
ROLLBACK;

\echo '### Q5 Reconcile, one post (the worker runs this for EVERY post)'
EXPLAIN (ANALYZE, BUFFERS) SELECT count(*) FROM likes WHERE post_id = :one;

\echo '### Index usage and HOT updates'
SELECT relname, indexrelname, idx_scan, pg_size_pretty(pg_relation_size(indexrelid)) AS size
FROM pg_stat_user_indexes WHERE relname IN ('likes', 'post_counters', 'posts', 'counter_flush_log') ORDER BY relname;
SELECT relname, n_tup_upd, n_tup_hot_upd,
       round(100.0 * n_tup_hot_upd / nullif(n_tup_upd, 0), 1) AS hot_pct, n_dead_tup
FROM pg_stat_user_tables WHERE relname IN ('likes', 'post_counters');

\echo '### Top statements (pg_stat_statements)'
SELECT calls, round(mean_exec_time::numeric, 3) AS mean_ms, round(total_exec_time::numeric, 1) AS total_ms,
       shared_blks_hit, shared_blks_read, left(regexp_replace(query, '\s+', ' ', 'g'), 90) AS query
FROM pg_stat_statements WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
ORDER BY total_exec_time DESC LIMIT 10;
