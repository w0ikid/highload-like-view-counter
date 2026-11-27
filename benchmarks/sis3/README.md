# SIS3 bench: database tuning

Separate Docker project `counters-sis3-bench`. Ports: REST 28080, gRPC 29090.
It never touches the app database or the SIS2 bench. Unlike SIS2 it uses a real
volume instead of tmpfs, because the data set is about 1–2 GB.

## Files

| File | What it does |
|---|---|
| `compose.yaml` | Primary with `pg_stat_statements`; profiles `replica` (streaming replica) and `pgbouncer` (transaction pooling) |
| `seed.sql` | About 1M posts, 10M likes and 2M flush-log rows |
| `explain.sql` | `EXPLAIN (ANALYZE, BUFFERS)` for every hot query, index usage, HOT-update ratio, top `pg_stat_statements` |
| `steps/01-indexes.sql` | Drop `likes_user_post_idx`, set `fillfactor=80` on `post_counters` |
| `steps/01b-restore-index.sql` | Put the index back (step 1 made reads slower) |
| `steps/02-partition-likes.sql` | HASH-partition `likes` by `post_id` (16 partitions) |
| `steps/02b-unpartition-likes.sql` | Undo step 2 (reads slower) |
| `steps/03-partition-flush-log.sql` | Daily RANGE partitions of `counter_flush_log` on a UUIDv7 `batch_id` (needs a one-line code change, see the file) |
| `steps/05-config.sql` | `shared_buffers`, `random_page_cost` and other settings (restart needed) |
| `run.py` | `up`, `seed`, `step`, `measure`, `lag`; also records cgroup CPU usage and throttling per run |
| `summarize.py` | Step table (mean of runs) from `summary.json` files |

Step 4 (PgBouncer) and step 6 (replica) are environment switches, not SQL.

## Flow (as run for the report)

Each step gets its own measurement, so every gain can be explained on its own.
`M` is the quick profile used in the report.

```sh
B=benchmarks/sis3/run.py
M="--posts 300000 --concurrency 50 --runs 2 --duration 10s --warmup 3s"
python3 $B up --profile replica --profile pgbouncer
python3 $B seed --posts 300000                    # ~1 min
python3 $B measure --label 00-baseline $M

python3 $B step steps/01-indexes.sql;          python3 $B measure --label 01-indexes $M
python3 $B step steps/01b-restore-index.sql;   python3 $B measure --label 01b-fillfactor-only $M
# 01c: query rewrite in repository.go, then rebuild: python3 $B up --profile replica --profile pgbouncer
python3 $B measure --label 01c-query-rewrite $M
python3 $B step steps/02-partition-likes.sql;  python3 $B measure --label 02-partition-likes $M   # stop worker during the copy
python3 $B step steps/02b-unpartition-likes.sql
python3 $B step steps/03-partition-flush-log.sql; python3 $B measure --label 03-flush-log-partitioned $M

# step 4: API through PgBouncer (the worker stays direct, see compose.yaml)
export SIS3_API_DSN='postgres://bench:bench_local@pgbouncer:5432/counters_bench?sslmode=disable'
python3 $B up --profile replica --profile pgbouncer; python3 $B measure --label 04-pgbouncer $M

# step 5: server settings (restart needed)
python3 $B step steps/05-config.sql
docker compose -f benchmarks/sis3/compose.yaml -p counters-sis3-bench restart postgres
python3 $B measure --label 05-config $M

# step 6: lag-tolerant reads to the replica
export SIS3_REPLICA_DSN='postgres://bench:bench_local@postgres-replica:5432/counters_bench?sslmode=disable'
python3 $B up --profile replica --profile pgbouncer; python3 $B measure --label 06-replica $M
python3 $B lag --probes 30

python3 benchmarks/sis3/summarize.py               # step table for the report
docker compose -f benchmarks/sis3/compose.yaml -p counters-sis3-bench --profile replica --profile pgbouncer down -v
```

The retention demo (DELETE vs DROP partition) and the mixed read+likes replica
test were run by hand. Their output and the inputs used are in
`benchmarks/results/sis3-03-retention/` and `benchmarks/results/sis3-06-replica/mixed-*`.

`measure` defaults: REST, operations read/views/likes, concurrency 10 and 50,
3 runs × (5 s warmup + 20 s). For the final before/after pair use
`--duration 60s --warmup 10s`. Use `--posts` if you seeded a different size.

Each `benchmarks/results/sis3-<label>/` holds:
- `summary.json`: RPS, p50/p95/p99, errors, replication lag at the end of each run;
- `plans-before-load.txt` and `plans-after-load.txt`: plans, index stats, HOT ratio, top statements for that run;
- `environment.json`: git HEAD, server settings, table sizes;
- `*.json.gz`: every request's latency.

## Notes

- `cmd/bench -posts N` spreads read, views and likes over random posts 1..N. Without the flag it keeps the SIS2 behaviour (posts 1..20 / 1..100), where everything is cached and the database is not really tested.
- The reconciler visits every post, which with 1M posts means 1M small transactions. Its interval is set to 24h here so it does not distort the window. The report discusses this.
- `ALTER SYSTEM` on the primary does not reach the replica. Tune the replica through the `-c` flags in `replica.sh`.
- `lag` timings include `docker exec` overhead (~70 ms locally). Use `replay_lag` from `pg_stat_replication` for the real lag.
