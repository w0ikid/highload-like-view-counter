#!/usr/bin/env python3
"""Print the SIS3 step table (mean of runs) from benchmarks/results/sis3-*/summary.json."""
import json
import pathlib
import statistics

RESULTS = pathlib.Path(__file__).resolve().parents[1] / 'results'
STEPS = ['00-baseline', '01-indexes', '01b-fillfactor-only', '01c-query-rewrite', '02-partition-likes',
         '03-flush-log-partitioned', '04a-direct-recheck', '04-pgbouncer', '05-config', '06-replica']


def main():
    print('| Step | Op | RPS | p50 ms | p95 ms | p99 ms | errors | PG CPU ms/req | PG throttled % |')
    print('|---|---|---|---|---|---|---|---|---|')
    for step in STEPS:
        path = RESULTS / f'sis3-{step}' / 'summary.json'
        if not path.exists():
            continue
        runs = json.loads(path.read_text())
        for op in ('read', 'views', 'likes'):
            rs = [r for r in runs if r['operation'] == op]
            if not rs:
                continue
            mean = lambda key: statistics.mean(r[key] for r in rs)
            # Reads of step 06 run on the replica, so take whichever PG served them.
            pg = 'postgres-replica' if step == '06-replica' and op != 'likes' else 'postgres'
            cpu = statistics.mean(r['cpu'][pg]['cpuSeconds'] * 1000 / (r['success'] + r['errors']) for r in rs)
            thr = statistics.mean(r['cpu'][pg]['throttledPct'] for r in rs)
            print(f"| {step} | {op} | {mean('rps'):.0f} | {mean('p50ms'):.2f} | {mean('p95ms'):.1f} | {mean('p99ms'):.1f} "
                  f"| {sum(r['errors'] for r in rs)} | {cpu:.3f} | {thr:.0f} |")


if __name__ == '__main__':
    main()
