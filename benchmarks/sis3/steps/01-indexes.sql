-- Step 1: indexes and storage for the real workload.
-- a) likes_user_post_idx(user_id, post_id). liked_by_me looks up (post_id,
--    user_id), which the primary key answers with 20 point probes. But the
--    planner may instead pick a "hashed SubPlan": read ALL likes of the user
--    through likes_user_post_idx and hash them (seen in the smoke run). That is
--    cheap for a user with few likes and bad for a power user. Dropping the
--    index removes one index write from every like/unlike and ~25% of the
--    table's size, and forces the per-post PK plan. Check Q1 in explain.sql.
--    (Keep it if a "posts I liked" page is added later.)
-- b) post_counters is updated on every like and every view flush. No indexed
--    column changes, so updates can be HOT if the page has free space;
--    fillfactor 80 leaves that space and stops index churn and bloat.
\set ON_ERROR_STOP on
DROP INDEX IF EXISTS likes_user_post_idx;
ALTER TABLE post_counters SET (fillfactor = 80);
VACUUM FULL post_counters;  -- rewrite so existing pages get the free space
ANALYZE post_counters;
SELECT pg_stat_reset();
