#!/usr/bin/env python3
"""SIS3 database-tuning bench. Destructive actions touch only counters-sis3-bench.

Typical flow (see README.md):
    python3 benchmarks/sis3/run.py up
    python3 benchmarks/sis3/run.py seed
    python3 benchmarks/sis3/run.py measure --label 00-baseline
    python3 benchmarks/sis3/run.py step steps/01-indexes.sql
    python3 benchmarks/sis3/run.py measure --label 01-indexes
"""
import argparse
import gzip
import json
import os
import pathlib
import subprocess
import time

HERE = pathlib.Path(__file__).resolve().parent
ROOT = HERE.parents[1]
PROJECT = 'counters-sis3-bench'
RESULTS = ROOT / 'benchmarks/results'


def compose(profiles=()):
    cmd = ['docker', 'compose', '-f', str(HERE / 'compose.yaml'), '-p', PROJECT]
    for p in profiles:
        cmd += ['--profile', p]
    return cmd


def run(args, **kw):
    return subprocess.run(args, cwd=ROOT, check=True, text=True, **kw)


def psql(sql_file=None, sql=None, variables=(), service='postgres', capture=True):
    cmd = compose(['replica'] if service == 'postgres-replica' else []) + [
        'exec', '-T', service, 'psql', '-X', '-v', 'ON_ERROR_STOP=1', '-U', 'bench', '-d', 'counters_bench']
    for v in variables:
        cmd += ['-v', v]
    if sql is not None:
        cmd += ['-At', '-c', sql]
        return run(cmd, capture_output=capture).stdout
    with open(sql_file) as stream:
        return run(cmd, stdin=stream, capture_output=capture).stdout


def replication_lag():
    """Bytes and time the replica is behind, or None without a replica."""
    out = psql(sql="SELECT coalesce(json_agg(json_build_object('app', application_name, 'state', state, "
                   "'replay_lag', replay_lag::text, 'lag_bytes', pg_wal_lsn_diff(pg_current_wal_lsn(), replay_lsn))), '[]') "
                   "FROM pg_stat_replication")
    return json.loads(out)


def cpu_stat(service):
    """cgroup v2 CPU counters; throttling shows when a container hits its cpus quota."""
    result = subprocess.run(['docker', 'exec', f'{PROJECT}-{service}-1', 'cat', '/sys/fs/cgroup/cpu.stat'],
                            text=True, capture_output=True)
    if result.returncode != 0:
        return None
    return {k: int(v) for k, v in (line.split() for line in result.stdout.splitlines())}


THROTTLE_SERVICES = ('api', 'postgres', 'postgres-replica', 'pgbouncer')


def throttle_delta(before, after):
    out = {}
    for service in THROTTLE_SERVICES:
        b, e = before.get(service), after.get(service)
        if b and e:
            periods = e['nr_periods'] - b['nr_periods']
            throttled = e['nr_throttled'] - b['nr_throttled']
            out[service] = {'periods': periods, 'throttled': throttled,
                            'throttledPct': round(100 * throttled / periods, 1) if periods else 0.0,
                            'cpuSeconds': round((e['usage_usec'] - b['usage_usec']) / 1e6, 2)}
    return out


def cmd_up(a):
    run(compose(a.profile) + ['up', '--build', '-d'])


def cmd_seed(a):
    # Worker off while the tables are rewritten; Redis holds only bench data.
    run(compose() + ['stop', 'worker'])
    print(psql(HERE / 'seed.sql', variables=[f'posts={a.posts}', f'avg_likes={a.avg_likes}', f'flush_rows={a.flush_rows}']))
    run(compose() + ['exec', '-T', 'redis', 'redis-cli', 'FLUSHDB'], stdout=subprocess.DEVNULL)
    run(compose() + ['start', 'worker'])


def cmd_step(a):
    print(psql(HERE / a.file))


def cmd_measure(a):
    out = RESULTS / f'sis3-{a.label}'
    out.mkdir(parents=True, exist_ok=False)
    binary = '/tmp/highload-counters-bench-sis3'
    run(['go', 'build', '-o', binary, './cmd/bench'])
    meta = {
        'label': a.label, 'arguments': {k: v for k, v in vars(a).items() if k != 'func'}, 'time': time.time(), 'logicalCPUs': os.cpu_count(),
        'gitHead': run(['git', 'rev-parse', 'HEAD'], capture_output=True).stdout.strip(),
        'gitStatus': run(['git', 'status', '--short'], capture_output=True).stdout,
        'settings': psql(sql="SELECT json_object_agg(name, setting) FROM pg_settings WHERE name IN "
                             "('shared_buffers','effective_cache_size','random_page_cost','work_mem','max_wal_size','max_connections')"),
        'tables': psql(sql="SELECT json_agg(json_build_object('table', relname, 'rows', n_live_tup, "
                           "'bytes', pg_total_relation_size(relid))) FROM pg_stat_user_tables"),
        'apiEnv': {k: os.environ.get(k, '') for k in ('SIS3_API_DSN', 'SIS3_REPLICA_DSN', 'SIS3_MAX_OPEN_CONNS', 'SIS3_PGBOUNCER_POOL')},
    }
    (out / 'environment.json').write_text(json.dumps(meta, indent=2))
    (out / 'plans-before-load.txt').write_text(psql(HERE / 'explain.sql', variables=[f'posts={a.posts}']))
    psql(sql='SELECT pg_stat_statements_reset()')
    summaries = []
    for op in a.operations.split(','):
        for concurrency in map(int, a.concurrency.split(',')):
            for r in range(1, a.runs + 1):
                for protocol in a.protocols.split(','):
                    run(compose() + ['exec', '-T', 'redis', 'redis-cli', 'FLUSHDB'], stdout=subprocess.DEVNULL)
                    label = f'{op}-c{concurrency}-{protocol}-r{r}'
                    address = 'http://localhost:28080' if protocol == 'rest' else 'localhost:29090'
                    cmd = [binary, '-protocol', protocol, '-address', address, '-op', op, '-posts', str(a.posts),
                           '-concurrency', str(concurrency), '-duration', a.duration, '-warmup', a.warmup, '-retries', '0']
                    before = {svc: cpu_stat(svc) for svc in THROTTLE_SERVICES}
                    result = run(cmd, capture_output=True)
                    after = {svc: cpu_stat(svc) for svc in THROTTLE_SERVICES}
                    with gzip.open(out / f'{label}.json.gz', 'wt') as stream:
                        stream.write(result.stdout)
                    data = json.loads(result.stdout)
                    data.pop('samples', None)
                    data.update({'run': r, 'command': cmd, 'replication': replication_lag(), 'cpu': throttle_delta(before, after)})
                    summaries.append(data)
                    (out / 'summary.json').write_text(json.dumps(summaries, indent=2))
                    print(label, 'RPS', round(data['rps']), 'p50', round(data['p50ms'], 2), 'p95', round(data['p95ms'], 2),
                          'p99', round(data['p99ms'], 2), 'errors', data['errors'],
                          'pg throttled %', data['cpu'].get('postgres', {}).get('throttledPct'), flush=True)
    # Same plans after load, plus pg_stat_statements / HOT counters of the run.
    (out / 'plans-after-load.txt').write_text(psql(HERE / 'explain.sql', variables=[f'posts={a.posts}']))
    print('Results:', out)


def cmd_lag(a):
    """Write on the primary, poll the replica until the row is visible."""
    samples = []
    for _ in range(a.probes):
        target = int(psql(sql='UPDATE post_counters SET views_count = views_count + 1 WHERE post_id = 1 RETURNING views_count').split()[0])
        start = time.monotonic()
        while int(psql(sql='SELECT views_count FROM post_counters WHERE post_id = 1', service='postgres-replica')) < target:
            time.sleep(0.005)
        samples.append((time.monotonic() - start) * 1000)
    samples.sort()
    # Includes `docker exec` overhead (~tens of ms); compare with replay_lag.
    print(json.dumps({'probes': len(samples), 'p50ms': samples[len(samples) // 2], 'maxms': samples[-1],
                      'pg_stat_replication': replication_lag()}, indent=2))


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(required=True)
    p = sub.add_parser('up', help='build and start the stack')
    p.add_argument('--profile', action='append', default=[], help='replica and/or pgbouncer')
    p.set_defaults(func=cmd_up)
    p = sub.add_parser('seed', help='load the SIS3 data set (destructive, bench DB only)')
    p.add_argument('--posts', type=int, default=1_000_000)
    p.add_argument('--avg-likes', type=int, default=10)
    p.add_argument('--flush-rows', type=int, default=2_000_000)
    p.set_defaults(func=cmd_seed)
    p = sub.add_parser('step', help='apply one steps/*.sql file')
    p.add_argument('file')
    p.set_defaults(func=cmd_step)
    p = sub.add_parser('measure', help='EXPLAIN + load test, saved under benchmarks/results/sis3-<label>')
    p.add_argument('--label', required=True)
    p.add_argument('--posts', type=int, default=1_000_000)
    p.add_argument('--operations', default='read,views,likes')
    p.add_argument('--concurrency', default='10,50')
    p.add_argument('--protocols', default='rest')
    p.add_argument('--runs', type=int, default=3)
    p.add_argument('--duration', default='20s')
    p.add_argument('--warmup', default='5s')
    p.set_defaults(func=cmd_measure)
    p = sub.add_parser('lag', help='measure replica visibility delay')
    p.add_argument('--probes', type=int, default=20)
    p.set_defaults(func=cmd_lag)
    a = parser.parse_args()
    a.func(a)


if __name__ == '__main__':
    main()
