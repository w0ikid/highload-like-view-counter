-- Step 1b: put likes_user_post_idx back (fillfactor from step 1 stays).
-- Measured in step 1: without the index read RPS fell ~38%. The planner had
-- been answering liked_by_me with ONE scan of the user's likes (hashed SubPlan,
-- ~8 buffers) and now needs 20 PK probes (~63 buffers). Hypothesis rejected.
\set ON_ERROR_STOP on
CREATE INDEX IF NOT EXISTS likes_user_post_idx ON likes(user_id, post_id);
ANALYZE likes;
SELECT pg_stat_reset();
