# SIS4: scale-out and resilience

Service: the like/view counter from SIS2–SIS3 (Go, PostgreSQL 17, Redis, REST
and gRPC). SIS4 adds a cache, asynchronous view processing through Kafka and
resilience patterns, deploys everything to Kubernetes (kind) with a horizontal
pod autoscaler, and load-tests the result up to 4000 offered RPS.

**Short version.**

- HPA scaled the API from 2 to 5–7 pods under load. CPU throttling of the API was **0** in
  ~40 000 CFS periods, because `GOMAXPROCS` follows the CPU limit.
- Kafka was switched off for 60 s under load. **Every accepted view was kept**:
  the circuit breaker sent 860k events to the Redis buffer, and after Kafka
  came back the consumer lag (310k) drained in ~10 s.
- A rolling update under load gave **0.01 %** failed reads.
- The real bottleneck is **not the API** but its stateful dependencies inside
  their CPU and memory limits. Redis was **OOMKilled** in two configurations (AOF fork plus
  copy-on-write did not fit the memory limit), and PostgreSQL and Redis were
  **CPU-throttled**, which sets read p99 to the 500 ms dependency timeout.
  Adding API pods does not fix this.

## 1. What was added

### 1.1 Architecture

```
            k6 (Job in cluster)
                  │  80% GET /v1/counters · 20% POST /v1/views
                  ▼
   Service api (NodePort) ──► api pods 2..8 (HPA, CPU 70%)
                  │
     ┌────────────┼─────────────────────────────┐
     ▼            ▼                             ▼
  Redis        PostgreSQL                    Kafka (topic view-events,
  · cache      · posts, likes,               6 partitions, key = postId)
  · dedup        post_counters                  │
  · fallback   · kafka_offsets                  ▼
    buffer        ▲    ▲                consumer pods (group, ≤6)
     │            │    └──── ApplyStream: counters + offsets, one tx
     └── worker ──┘ (singleton; drains the fallback buffer, reconcile)
```

Views before SIS4: API → Redis Lua (dedup + `HINCRBY pending`) → worker flushes
to PostgreSQL every 1 s. One worker, protected by an advisory lock.

Views in SIS4 (`VIEW_PIPELINE=kafka`): API → Redis dedup only → Kafka → consumer
group → PostgreSQL. The old Redis path is kept as the **fallback**.

### 1.2 Caching (`internal/infrastructure/redis/cache.go`)

`CachedCounters` is a cache-aside decorator over the PostgreSQL repository.

| Data | Key | TTL | Invalidation |
|---|---|---|---|
| Post existence (`RequirePosts`, every views batch) | `cache:post:{id}` | 10 min | not needed: the API never deletes posts |
| `GetCounters` response | hash `cache:counters:{user}`, field = id list | 1 s (`CACHE_TTL`) | `SetLike` deletes the user's hash: you always see your own like at once |

- **Stampede protection:** concurrent misses for the same key collapse into one
  PostgreSQL query (`singleflight`).
- **Fail-open:** a Redis error or timeout only increments `cache_errors` and
  the request goes to PostgreSQL. A Redis outage costs latency, not
  availability, but it moves all the load to PostgreSQL (see §4.2).
- Staleness is bounded: other users' likes and new views appear after ≤ 1 s.
  Views were already eventually consistent (1 s flush), so this adds no new
  kind of staleness.

### 1.3 Kafka (`internal/infrastructure/kafka`, `internal/worker/consumer`)

- **Producer:** messages are keyed by `postId`, so all views of a post go to one
  partition and consumers never update the same row concurrently. Batching
  uses `BatchTimeout` 2 ms, `RequiredAcks=1`, and `MaxAttempts=1`: retries are
  the breaker's job.
- **Consumer** (`cmd/consumer`, Deployment, 2 replicas, ≤ 6 = partition count)
  collects up to 1000 messages or 200 ms of them, adds them up per post and
  applies them in **one transaction** with `UPDATE … FROM unnest(ids, deltas)`.
- **Exactly-once effect on at-least-once delivery:** in the same transaction
  it locks and advances `kafka_offsets(topic, partition, next_offset)`
  (migration `00003`). A redelivered message (crash or rebalance before the
  Kafka commit) has `offset < next_offset` and is skipped. The Kafka offset is
  committed only after the PostgreSQL commit.
- A malformed message is skipped, but its offset still advances, so one bad
  message cannot block a partition. A dead-letter topic is the next step.

### 1.4 Resilience patterns

| Pattern | Where | Behaviour |
|---|---|---|
| Timeouts / budgets | all dependency calls (from SIS2) | Redis 100 ms, PostgreSQL 500 ms, request 1 s, Kafka publish 200 ms |
| Circuit breaker | `pkg/breaker` around Kafka publish | 5 consecutive failures → open for 5 s → one half-open probe |
| Fallback | Kafka failed/open → `HINCRBY pending` in Redis | the existing worker flushes it to PostgreSQL; if Redis also fails, the dedup keys are released and the client gets 503, so a retry is not counted as a duplicate |
| Retry with backoff + jitter | consumer → PostgreSQL | 100 ms … 5 s, unlimited; offsets do not move, nothing is lost |
| Idempotency | `kafka_offsets`, `counter_flush_log` | redelivery is harmless |
| Fail-open cache | `CachedCounters` | Redis down → PostgreSQL |
| Graceful shutdown | API (SIS2) + `preStop` + producer `Close()` | drain HTTP/gRPC, flush producer, consumer finishes its batch |
| Readiness ≠ liveness | probes | readiness checks PostgreSQL + Redis only (Kafka has a fallback); liveness is process-only, so a dependency outage never restarts pods |

The app counters (`cache_*`, `kafka_*`, `breaker_opened`, `consumer_*`) are
served by `expvar` at `/debug/vars`.

## 2. Kubernetes deployment (`deploy/k8s/`)

One-node kind cluster on a laptop (16 CPU) with metrics-server.

| Workload | Kind | requests → limits | QoS | Notes |
|---|---|---|---|---|
| api | Deployment + **HPA 2..8 @ 70 % CPU** | 250m/64Mi → 1 CPU/192Mi | Burstable | startup/readiness/liveness probes, `preStop` 5 s, grace 20 s, `maxSurge 1 / maxUnavailable 0`, PDB `minAvailable 1`, `GOMAXPROCS` and `GOMEMLIMIT` from limits |
| consumer | Deployment ×2 | 100m/32Mi → 500m/128Mi | Burstable | scales up to the partition count |
| worker | Deployment ×1, `Recreate` | 50m → 250m | Burstable | singleton (advisory lock) |
| postgres | StatefulSet + PVC | 1 CPU/512Mi = limits | **Guaranteed** | `synchronous_commit=off` |
| redis | StatefulSet + PVC | 500m/1Gi = limits | **Guaranteed** | AOF everysec, `maxmemory 256mb`, `volatile-lru` |
| kafka | StatefulSet + PVC | 500m → 1 CPU, 640Mi | Burstable | KRaft single broker, 6 partitions, RF = 1 |
| migrate / topic / seed | Jobs | | | 10 000 posts |

HPA behaviour: scale up by at most 2 pods every 15 s with no stabilization
window, and scale down by 1 pod every 30 s after 60 s of stability, so the
deployment does not flap.

**Why these choices.**

- The API is Burstable, so the HPA percentage counts against a small request
  (250m), while a pod can still burst to 1 CPU.
- The databases are Guaranteed, so they are evicted last.
- Running PostgreSQL, Redis and Kafka as single-replica StatefulSets is a lab
  simplification. Production would use an operator (CloudNativePG,
  Strimzi) or a managed service, with replicas and failover.

## 3. Load test

`benchmarks/sis4/load.js` runs as a k6 **Job inside the cluster**, so the
laptop's port-forward is not the bottleneck and the Service spreads load over
all pods.

- **Executor:** `ramping-arrival-rate`, which keeps the offered rate fixed even
  when the service slows down. Stages are 1 min to 1000 RPS, 1 min to 2000,
  2 min to 4000, 2 min at 4000, and 1 min down.
- **Mix:** 80 % `GET /v1/counters` (a feed of 20 posts; 20 users × 10 feeds)
  and 20 % `POST /v1/views` (20 events, random posts out of 10 000, unique
  viewers).
- **Sampling:** `benchmarks/sis4/run.py` records every ~7 s HPA replicas and
  CPU, `kubectl top` for every pod, Kafka consumer lag, and app counters. It
  also records `cpu.stat` throttling before and after the run. Every run starts
  with an empty Redis and fresh pods.

| Run | Chaos | avg RPS | read p50 / p95 / p99, ms | read err | views p50 / p95 / p99, ms | views err | cache hit | max pods | max lag |
|---|---|---|---|---|---|---|---|---|---|
| 1 (Redis 96mb / 128Mi, peak 1500) | – | 927 | 0.4 / 0.9 / 71.5 | 0.10 % | 2.6 / 17.4 / 72.4 | **45.5 %** | 47 % | 2 | 1 180 |
| 2 (Redis 256mb / 512Mi) | – | 2 569 | 0.3 / 333 / 501 | 6.4 % | 3.5 / 500 / 501 | 22.2 % | 73 % | 6 | 2 379 |
| **3 baseline** (Redis 256mb / 1Gi) | – | 2 562 | 0.3 / 223 / 501 | 2.6 % | 3.4 / 251 / 502 | 9.9 % | 84 % | 7 | 1 763 |
| 4 kafka-chaos | Kafka down 150–210 s | 2 571 | 0.2 / 150 / 350 | 0.75 % | 2.9 / 190 / 460 | 5.6 % | 88 % | 5 | 309 960 |
| 5 rollout | `rollout restart` at 150 s | 2 572 | 0.2 / 126 / 214 | **0.01 %** | 3.1 / 170 / 228 | 5.2 % | 89 % | 6 | 2 099 |

"avg RPS" is the average over the whole ramp; the plateau is 4000 offered. The
median stays under 4 ms in every run, so the trouble is the tail. Runs 3–5 have
the same configuration; their spread (read p99 214–501 ms) shows how noisy one
laptop is. Only effects larger than that spread are claimed below.

![baseline](sis4/baseline.png)

## 4. Bottleneck analysis

### 4.1 Redis memory: the dedup window does not fit, and the fork does not fit the limit

Each accepted view leaves a dedup key `dedup:{post}:{viewer}` with a 1 h TTL.
At the plateau that is ~800 view requests/s × 20 events = **16 000 new keys/s**.
A 1 h window would need about 57M keys, **~5 GB**.

- **Run 1** (`maxmemory 96mb`, limit 128Mi): Redis was **OOMKilled 5 times**.
  The data was under `maxmemory`, but the AOF rewrite `fork()` doubles resident
  memory through copy-on-write. The child is in the same cgroup, so the kernel
  killed the container. While Redis restarted, views failed with 503 (45 %),
  but reads survived (0.1 % errors) because the cache fails open.
- **Run 2** (256mb / 512Mi): OOMKilled again at t ≈ 320 s, at 477 Mi RSS.
  Run 2 also shows a **cascade**: with Redis gone every read went to
  PostgreSQL, PostgreSQL went to its full 1 CPU (995m), and reads hit the
  500 ms timeout (6.4 % errors). See chart below.
- **Run 3+** (256mb / **1Gi**): no restarts. Redis evicts the oldest dedup keys
  (`evicted_keys` 315k in run 2), so **the effective dedup window shrinks** from
  1 h to a few minutes under this load.

![run 2](sis4/run2-redis-aof-oom.png)

**Lessons and fixes.**

- (a) A Redis memory limit must be about 2–4× `maxmemory` when persistence
  forks. Otherwise, turn AOF/RDB off on the cache instance and keep a separate
  persistent instance for the fallback buffer.
- (b) Exact per-viewer dedup for 1 h does not scale in RAM. Options are a
  shorter window, a Bloom filter per post-hour (`BF.ADD`, ~1–2 bytes per entry
  instead of ~90), or sharding the dedup keys over a Redis Cluster (the keys
  already share one hash tag, `{views}`, which would have to change).

### 4.2 CPU limits on the stateful pods: throttling → p99 = timeout

The API itself was never the limit:

- **0 throttled periods** out of 14 527 (run 3).
- Total API CPU at the plateau was 1.0–1.4 cores over 5–7 pods (~200–300m each,
  while the limit is 1 CPU).
- Read p50 was 0.2–0.3 ms, because most reads are cache hits.

The p99 comes from the dependencies (`cpu.stat` totals since pod start, runs 1–5
for PostgreSQL and runs 3–5 for Redis):

| Pod | limit | nr_throttled / nr_periods | throttled time |
|---|---|---|---|
| postgres | 1 CPU | 1 018 / 22 725 | **645 s** |
| redis | 500m | 1 850 / 14 942 (12 %) | 90 s |
| api (all pods, run 3) | 1 CPU each | **0** / 14 527 | 0 |

- **PostgreSQL** runs many backend processes. Together they use up the 100 ms
  CFS quota early in a period, and then **every** query waits for the next
  period. The average CPU (`kubectl top`: 485–725m) looks fine, yet single
  queries stall for tens of ms. The 500 ms PostgreSQL timeout then turns the
  stall into a 503. That is why read and views **p99 sit at ~500 ms** in run 3.
- **Redis** is single-threaded, so 500m means it stops for half of every
  throttled period. Redis calls have a 100 ms budget, so throttling turns into
  `cache_errors` (152k in run 3). Each error sends a read to PostgreSQL
  (fail-open), which makes the PostgreSQL problem worse. Most of the views
  errors (5–10 %) are Redis dedup timeouts.
- **HPA does not help here.** It scales on API CPU and adds API pods (up to 7),
  but every new pod sends more concurrent queries to the same throttled
  PostgreSQL and Redis.

**Fixes, in order:**

1. Give PostgreSQL and Redis more CPU, or drop their CPU **limit** and keep the
   request, so they get CPU scheduling priority without CFS throttling.
2. Put PgBouncer in front of PostgreSQL: in SIS3 it gave +50–85 %.
3. Raise the Redis budget from 100 ms to ~250 ms only after (1); otherwise it
   only hides the throttling.
4. Long-term: a read replica (SIS3) and Redis Cluster.

### 4.3 HPA reaction time

HPA needed **~60–90 s** from crossing 70 % to the next replica (chart). The
delay comes from the metrics-server scrape (15 s), the HPA sync (15 s), pod
start (~2 s, startup probe), and the time before the new pod gets traffic. On
the ramp (1000 RPS per minute) the existing pods carry the extra load in the
meantime, up to 93–104 % of request.

Ways to shorten it: scale on RPS or in-flight requests instead of CPU
(custom metrics via Prometheus Adapter or KEDA), keep a higher `minReplicas`
for known peaks, or lower the target to ~50 % to leave more headroom.

### 4.4 Kafka failure (run 4)

![kafka chaos](sis4/kafka-chaos.png)

- **0–150 s:** Kafka published, lag < 2 000 events (≤ 1 consumer batch).
- **150 s:** `kubectl scale statefulset kafka --replicas=0`. After 5 failed
  publishes on each pod the breaker opened. Then it failed fast instead of
  spending the 200 ms timeout on every request, with one probe every 5 s
  (`breaker_opened` = 28 transitions over all pods). **859 580 views** went to
  the Redis fallback buffer, and the worker flushed them to PostgreSQL every
  second.
- **210 s:** Kafka came back. The breakers closed after their next probe. The
  consumers needed ~30 s to rejoin the group: the lag rose to **309 960**, then
  drained in ~10 s at ~30k events/s.
- During the outage, views p99 did **not** rise (run 4: 460 ms, against 502 ms
  in run 3).
- No views were lost. Events published to Kafka (3.21M) match events applied
  by the consumers (3.21M; the counters differ by < 0.01 %, because pods
  removed by scale-down take their counters with them). The fallback hash was
  empty at the end, so all 0.86M fallback events were flushed by the worker.

**Weak spots:**

- One broker with RF = 1: losing its PVC loses the unconsumed events. Use
  3 brokers, `min.insync.replicas=2` and `acks=all`.
- Consumer rejoin takes ~30 s. Shorter `session.timeout`/`heartbeat` settings
  and static group membership would cut it.

### 4.5 Rolling update under load (run 5)

`kubectl rollout restart deploy/api` at 150 s, at ~2 500 RPS:

- reads failed **0.01 %** (99 of 864k);
- views failures (5.2 %) were at the same level as in runs 3 and 4, so they
  come from the Redis budget, not from the rollout.

What makes it work:

- `maxUnavailable: 0` and `maxSurge: 1`: capacity never drops;
- readiness gates traffic to a new pod;
- `preStop` waits 5 s, so endpoints are removed before the server stops;
- `http.Server.Shutdown` and `grpc.GracefulStop` drain requests in flight;
- the PDB stops voluntary evictions from taking all pods.

### 4.6 Cache effect

The hit ratio was 84–89 % at the plateau. Reads that hit the cache take
~0.2 ms (p50) against a few ms through PostgreSQL. The cache-down window in run 2 shows what the cache saves:

- without the cache, PostgreSQL CPU went from ~300m to **~1 000m** (its limit);
- read p95 went from < 1 ms to 333 ms.

The cache is the reason 4 000 RPS fits on a 1-CPU database at all.

The trade-off is a ≤ 1 s stale view of other users' likes. The cache is keyed
per user, so the hit ratio depends on how often the same user repeats the same
feed. With many users and long-tail feeds it would drop. A per-post counter
cache plus a separate per-user "liked" lookup would share entries better.

## 5. Cost of capacity

Resources reserved (requests) at the run-3 peak, ~4 000 offered RPS:

| Component | Pods | CPU request | Memory request |
|---|---|---|---|
| api | 7 (HPA) | 1.75 | 0.45 Gi |
| postgres | 1 | 1.0 | 0.5 Gi |
| redis | 1 | 0.5 | 1.0 Gi |
| kafka | 1 | 0.5 | 0.63 Gi |
| consumer + worker | 3 | 0.25 | 0.1 Gi |
| **Total** | 13 | **4.0 vCPU** | **2.7 Gi** |

- At idle the HPA keeps 2 API pods: **~2.75 vCPU** in total.
- So autoscaling saves about a third of the peak reservation.
- At typical cloud prices (~$25–30 per vCPU-month on demand) the peak footprint
  costs about $100–120 a month.
- The cheapest next 2× of capacity is **not more API pods** but CPU for
  PostgreSQL and Redis (§4.2). The API runs at ~25 % of its limits.
- A cluster autoscaler only becomes relevant once the nodes run out of
  allocatable CPU. On this one-node kind cluster it was not used.

## 6. What helped and what did not

| Change | Effect | Kept |
|---|---|---|
| Redis cache (cache-aside, singleflight, fail-open) | 84–89 % hits, read p50 0.2 ms; PostgreSQL ~3× lower CPU | yes |
| Kafka + idempotent consumer | views decoupled from PostgreSQL, consumers scale per partition, lag < 2k events | yes |
| Breaker + Redis fallback | 60 s Kafka outage: 0 lost views, no latency rise | yes |
| HPA on API CPU | 2 → 7 pods, no throttling | yes, but it scales the part that is not the bottleneck |
| `GOMAXPROCS` = CPU limit | 0 throttled periods on the API | yes |
| Redis memory limit = maxmemory | OOMKilled by the AOF fork | no → 4× headroom |
| CPU limits on PostgreSQL/Redis | throttling → p99 = timeout | to change (§4.2) |

## 7. Limits

- One laptop, one-node kind cluster, other projects running at the same time.
  Runs 3–5 have the same configuration and differ by up to 2× in p99, so only
  effects larger than that are claimed.
- Single replicas of PostgreSQL, Redis and Kafka: no failover tested.
- Test authentication (`X-User-ID`), synthetic uniform post choice, 20 users.
- `expvar` counters reset when a pod restarts (run 5 restarted the API in the
  middle of the run).
- The fixes in §4.2 are proposed, not measured.

## 8. AI usage

The code, manifests, scripts and this report were prepared with an AI
assistant (Claude Code). The author checks the numbers against the result
files and must be able to explain every design decision and trade-off.

## 9. Reproduce

See `deploy/k8s/README.md`.

- Load test: `python3 benchmarks/sis4/run.py NAME --peak 4000 [--chaos kafka|rollout]`.
- Charts and the table: `benchmarks/sis4/charts.py`.
- PDF: `benchmarks/sis4/pdf.py`.
- Raw results: `benchmarks/results/sis4-*`.
