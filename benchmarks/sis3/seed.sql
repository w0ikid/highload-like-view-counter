-- SIS3 data set. Usage (psql variables, defaults shown):
--   psql -v posts=1000000 -v avg_likes=10 -v flush_rows=2000000 -f seed.sql
-- ~1M posts, ~10M likes, ~2M flush-log rows: big enough that indexes and
-- buffers matter (SIS2 had 100 posts, everything sat in shared_buffers).
\set ON_ERROR_STOP on
\if :{?posts} \else \set posts 1000000 \endif
\if :{?avg_likes} \else \set avg_likes 10 \endif
\if :{?flush_rows} \else \set flush_rows 2000000 \endif
\timing on

TRUNCATE likes, counter_flush_log, post_counters, posts;

INSERT INTO posts(id, title)
SELECT n, 'Post ' || n FROM generate_series(1, :posts) n;

-- Each post gets 0..2*avg_likes likes from pseudo-random users 1..1M.
-- (u*3) mod 1M is injective for u < 333k, so (post_id, user_id) never repeats.
INSERT INTO likes(post_id, user_id, created_at)
SELECT p, ((p * 31 + u * 3) % 1000000) + 1, now() - random() * interval '30 days'
FROM generate_series(1, :posts) p,
     LATERAL generate_series(1, (random() * 2 * :avg_likes)::int) u;

INSERT INTO post_counters(post_id, likes_count, views_count)
SELECT p.id, coalesce(l.n, 0), (random() * 1000)::bigint
FROM posts p
LEFT JOIN (SELECT post_id, count(*) n FROM likes GROUP BY post_id) l ON l.post_id = p.id;

-- One applied batch per second for the last flush_rows seconds (~23 days at 2M).
INSERT INTO counter_flush_log(batch_id, applied_at)
SELECT gen_random_uuid(), now() - n * interval '1 second'
FROM generate_series(1, :flush_rows) n;

VACUUM ANALYZE;

SELECT relname, n_live_tup, pg_size_pretty(pg_total_relation_size(relid)) AS total_size
FROM pg_stat_user_tables ORDER BY pg_total_relation_size(relid) DESC;
