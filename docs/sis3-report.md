# SIS3: database tuning report (DRAFT)

> **Status: skeleton.** Measured numbers are not in yet; every `TODO` cell
> gets filled from `benchmarks/results/sis3-*`. Text marked **Expected** is a
> hypothesis written before measuring. Keep it if the data agrees, rewrite it if
> not. Never fill a cell by hand without a result file behind it.

Service: the same like/view counter as SIS2 (Go, PostgreSQL 17, Redis). SIS3
changes only the database side: schema, indexes, partitioning, connection
pooling, a read replica and server settings. Every change is measured on its
own, so every gain has its own explanation.

## 1. Workload

| # | Query (from `postgres/counter/repository.go`) | Who calls it | How often |
|---|---|---|---|
| Q1 | `GetCounters`: 20 rows of `post_counters` + `EXISTS` in `likes` for "liked by me" | every read | most frequent |
| Q2 | `RequirePosts`: `count(*) FROM posts WHERE id = ANY(...)` | every views batch | high |
| Q3 | `SetLike`: `SELECT ... FOR UPDATE` on the counter row, `INSERT/DELETE` in `likes`, `UPDATE` counter | every like/unlike | high, write |
| Q4 | `ApplyBatch`: insert into `counter_flush_log`, then **one `UPDATE` per post** | worker, every 1 s | background, write |
| Q5 | `Reconcile`: `count(*) FROM likes WHERE post_id=$1`, **for every post** | worker, every 1 min | background, heavy at scale |

Reads must be fast (p95/p99). Writes are short transactions on hot rows.
Views reach PostgreSQL only in batches through the worker (Redis absorbs them).

## 2. Data set

SIS2 used 100 posts. The whole database was a few MB and lived in
`shared_buffers`, so indexes and plans did not matter. SIS3 seeds
(`benchmarks/sis3/seed.sql`):

| Table | Rows | Size |
|---|---|---|
| posts | 1 000 000 | TODO |
| likes | ~10 000 000 | TODO |
| post_counters | 1 000 000 | TODO |
| counter_flush_log | 2 000 000 (~23 days of batches) | TODO |

The bench client picks random posts across all 1M (`cmd/bench -posts`), so
the hot set no longer fits in a few pages.

## 3. Method

- Separate Docker project `counters-sis3-bench` with fixed limits: API 2 CPU, PostgreSQL 2 CPU / 2 GB, replica 2 CPU / 2 GB, PgBouncer 1 CPU, Redis 1 CPU.
- Load: `cmd/bench` over REST, operations `read`, `views`, `likes`, concurrency 10 and 50, 3 runs per point. Steps use 5 s warmup + 20 s. The final baseline and final state use 10 s + 60 s.
- Every step: apply the change, then `run.py measure`. That saves the plans before and after load, `pg_stat_statements`, index usage and the HOT-update ratio.
- Latency is end-to-end at the client and includes errors. p95/p99 are taken from all requests of a run, and the table shows the mean of 3 runs.
- One laptop with other containers running in the background, so absolute numbers are rough. Compare steps with each other, not with other machines.

## 4. Schema and indexes

### 4.1 Before (migrations 00001)

```
posts(id PK, title)
post_counters(post_id PK → posts, likes_count, views_count)
likes(post_id → posts, user_id, created_at, PK(post_id, user_id))
  + likes_user_post_idx(user_id, post_id)
counter_flush_log(batch_id uuid PK, applied_at)
```

### 4.2 Changes and why

| Change | Why |
|---|---|
| Drop `likes_user_post_idx` | No query filters by `user_id` alone. "Liked by me" is `(post_id, user_id)`, which the PK covers. The extra index costs one more B-tree write on every like/unlike. Smoke run showed the planner sometimes uses it for a *hashed SubPlan* (read all likes of the user, then hash). That is fine for a new user and bad for a power user. |
| `post_counters` `fillfactor = 80` | The row is updated on every like and every flush. No indexed column changes, so PostgreSQL can do a **HOT update** (new row version on the same page, no index write), but only if the page has free space. Default fillfactor 100 leaves none. |
| `ApplyBatch`: one `UPDATE ... FROM unnest(ids, deltas)` instead of N updates | N round trips become 1. Plan Q4b is in `explain.sql`. *Code change, optional step.* |
| HASH partitions on `likes(post_id)` | see §6 |
| RANGE partitions on `counter_flush_log` | see §6 |

## 5. Query plans (EXPLAIN ANALYZE, BUFFERS)

Full output: `benchmarks/results/sis3-<step>/plans-*.txt`. Put the short form
here: plan shape, execution time, buffers hit/read.

| Query | Before: plan / time / buffers | After: plan / time / buffers | What changed |
|---|---|---|---|
| Q1 GetCounters | TODO | TODO | TODO |
| Q2 RequirePosts | TODO | TODO | TODO |
| Q3 SetLike (3 statements) | TODO | TODO | TODO |
| Q4 ApplyBatch (per post vs batched) | TODO | TODO | TODO |
| Q5 Reconcile (one post) | TODO | TODO | TODO |

Seen in the smoke run (20k posts, not final):
- Q1 before: `Index Scan post_counters_pkey` + hashed `SubPlan` over `likes_user_post_idx` (`user_id = 1`).
- Q1 after partitioning: the SubPlan is an `Append` over 16 partitions, but **run-time pruning** touches only one partition per post (loops add up to 20). Planning time went up from about 0.2 ms to about 0.8 ms (one sample), which is the cost of partitioning a table with 16 children.
- Q2 is an `Index Only Scan` on `posts_pkey`, but with `Heap Fetches` > 0 until VACUUM sets the visibility map.

## 6. Partitioning

### 6.1 `likes`: HASH by `post_id`, 16 partitions

Every like query filters on `post_id`, so each query touches exactly one partition.

**Expected:** point lookups will **not** get much faster on one node, because a B-tree over 10M rows is only about one level deeper than over 600k. The real gains:
- each partition's index is 1/16 of the size, so its upper levels stay in cache;
- autovacuum and `REINDEX` work on one partition at a time;
- it gets the table ready for sharding by `post_id` later (same key).

Cost: more planning time and an `Append` node.

| Metric | Before | After |
|---|---|---|
| read p95 / p99 (c=50) | TODO | TODO |
| likes p95 / p99 (c=50) | TODO | TODO |
| Q1 planning time | TODO | TODO |
| likes PK index depth / size | TODO | TODO |

### 6.2 `counter_flush_log`: RANGE by day

Problem found: the table grows forever. One row per flushed batch is about 86k rows a day, and nothing deletes them.

Retention through daily partitions means `DROP TABLE` of an old day: instant, with no dead rows and no vacuum.

Catch: a partitioned table's primary key **must include the partition key**.
Partitioning by `applied_at` would make the key `(batch_id, applied_at)`, and
`ON CONFLICT (batch_id)` could no longer catch a replayed batch. That would break
idempotency, which SIS2 tested.

Solution: generate `batch_id` as **UUIDv7**, which is time-ordered, and partition
on `batch_id` itself. The key stays `batch_id` alone. Side effect: new IDs land on
the right edge of the B-tree instead of random pages (random v4 keys cause page
splits).

| Metric | Before | After |
|---|---|---|
| Delete 1 day of rows | TODO (`DELETE`, time + WAL) | TODO (`DROP` partition) |
| flush-log insert p99 | TODO | TODO |

## 7. Read replica

Async streaming replica (`pg_basebackup -R`). `GetCounters` and `RequirePosts`
go to the replica, and everything that writes stays on the primary
(`counter.Repository.WithReader`). The worker uses the primary only.

Why these reads are fine on a replica: counters are already eventually
consistent, since views come through Redis with a delay of up to 1 s.

Risk: **read-your-writes**. A user likes a post and reads it back from the
replica. If the replica is behind, `liked_by_me` is still `false`. Ways to deal
with it, to discuss:
- read from the primary for N ms after this user's write (sticky);
- wait for the replica to reach the write's LSN;
- let the client update its own UI after a successful like (cheapest).

| Metric | Primary only | With replica |
|---|---|---|
| read RPS / p95 / p99 (c=50) | TODO | TODO |
| likes p95 / p99 (c=50), primary less busy | TODO | TODO |
| replica `replay_lag` under load (p50 / max) | – | TODO |
| write → visible on replica (`run.py lag`) | – | TODO |

**Expected:** read throughput goes up because reads get their own 2 CPUs.
Writes get faster too because the primary no longer serves reads. Lag stays in
milliseconds locally.

Failover is not automated here. Without Patroni or similar, losing the primary
means promoting the replica by hand.

## 8. Connection pooling

Before: each Go process has its own pool (`database/sql`, max 20 open). Now it
is set through `POSTGRES_MAX_OPEN_CONNS` / `POSTGRES_MAX_IDLE_CONNS`.

Every PostgreSQL connection is a separate OS process with its own memory, and
too many active ones fight over CPU and locks. PgBouncer in **transaction**
mode lets many client connections share a small set of server connections.

Catch found: the worker takes a **session-level** `pg_try_advisory_lock` so that
only one worker runs. In transaction mode the server connection goes back to the
pool after each transaction, so the lock would belong to some random session.
The worker therefore connects to PostgreSQL directly, and only the API goes
through PgBouncer. `lib/pq` uses unnamed prepared statements, which work in
transaction mode.

| Setup | read p95 / p99 (c=50) | likes p95 / p99 (c=50) | server connections |
|---|---|---|---|
| Go pool 20, direct | TODO | TODO | TODO |
| Go pool 100, direct | TODO | TODO | TODO |
| PgBouncer, pool 20 | TODO | TODO | TODO |

**Expected:** with one API instance, PgBouncer adds one network hop and gains
little. Its value shows with many API instances (N × 20 connections without it).
If there is no gain, say so.

## 9. Server settings

| Setting | Default | Set | Why |
|---|---|---|---|
| shared_buffers | 128MB | 512MB | the hot set of indexes and counters must fit |
| effective_cache_size | 4GB | 1536MB | tell the planner how much memory the container really has |
| random_page_cost | 4 | 1.1 | SSD: random read costs about the same as sequential |
| work_mem | 4MB | 16MB | aggregates and sorts |
| max_wal_size | 1GB | 2GB | fewer forced checkpoints under writes |
| synchronous_commit | on | **on (unchanged)** | off would be a big write gain, but a crash can lose likes that were already acknowledged |

## 10. Before / after summary

Mean of 3 runs, REST.

| Step | read c=50 RPS | read p95 | read p99 | likes c=50 RPS | likes p95 | likes p99 | views p99 |
|---|---|---|---|---|---|---|---|
| 00 baseline | TODO | TODO | TODO | TODO | TODO | TODO | TODO |
| 01 indexes + fillfactor | TODO | | | | | | |
| 02 partition likes | TODO | | | | | | |
| 03 partition flush log | TODO | | | | | | |
| 04 PgBouncer | TODO | | | | | | |
| 05 settings | TODO | | | | | | |
| 06 read replica | TODO | | | | | | |
| **final vs baseline (60 s)** | TODO | | | | | | |

## 11. Explanation of every gain

For every row in §10: what changed in the plan or the system, which metric shows
it, and how big the effect is. Template:

> **Step N: <name>.** Plan / stat change: *TODO (e.g. HOT ratio 0% → 95%,
> idx_scan, buffers read → hit)*. Effect: *p99 X → Y ms*. Why: *one sentence*.

If a step gave no gain (likely for partitioning and PgBouncer with a single
API instance), say it and explain why. That is a valid result.

## 12. Other findings

- **The reconciler does not scale.** It runs one transaction per post every minute, which at 1M posts is 1M transactions a minute. In the bench it is turned off during the measurement window (`RECONCILE_INTERVAL=24h`). Fix ideas: reconcile only posts that changed (a dirty set in Redis), or batches of posts per transaction.
- **`RequirePosts` hits PostgreSQL on every views batch.** It could go to the replica (done), or to a Redis/in-process cache of existing post IDs (caching topic, out of SIS3 scope).
- **p99 around 40–75 ms already in SIS2**, on a container with `cpus: 2`. Possibly CFS throttling (100 ms quota period). Check `nr_throttled` in the container's `cpu.stat` before blaming the database.

## 13. Limits

- One host, no real network, background load from other containers.
- Async replica only, no automatic failover.
- Synthetic data: uniform post choice, no Zipf-like popularity skew.
- Test auth (`X-User-ID`); every read uses `user_id = 1`.

## 14. AI usage

Scripts, step SQL and this draft were prepared with an AI assistant (Claude Code).
The author checks every number against the result files and must be able to
explain every plan and trade-off.

## 15. Reproduce

See `benchmarks/sis3/README.md`. Raw results: `benchmarks/results/sis3-*`.
