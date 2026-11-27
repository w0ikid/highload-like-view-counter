-- Step 5: server settings sized for the bench container (2 CPU, 2 GB).
-- shared_buffers needs a restart: docker compose ... restart postgres
ALTER SYSTEM SET shared_buffers = '512MB';        -- default 128MB; hot set must fit
ALTER SYSTEM SET effective_cache_size = '1536MB'; -- planner hint: OS cache size
ALTER SYSTEM SET random_page_cost = 1.1;          -- SSD, random reads ~ sequential
ALTER SYSTEM SET work_mem = '16MB';               -- reconcile/aggregates
ALTER SYSTEM SET max_wal_size = '2GB';            -- fewer forced checkpoints under writes
ALTER SYSTEM SET checkpoint_completion_target = 0.9;
ALTER SYSTEM SET wal_compression = 'lz4';
-- Deliberately NOT changed: synchronous_commit stays on. Turning it off would
-- look like a big write gain but can lose acknowledged likes on a crash.
