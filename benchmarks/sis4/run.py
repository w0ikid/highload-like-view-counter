#!/usr/bin/env python3
"""SIS4 load test runner.

Runs benchmarks/sis4/load.js as a k6 Job inside the kind cluster and samples,
every 5 s: HPA replicas and CPU, per-pod CPU/memory (metrics-server), CFS
throttling of api pods, Kafka consumer lag and the app's expvar counters.

  python3 benchmarks/sis4/run.py NAME [--peak 1500] [--chaos kafka|rollout|none]

--chaos kafka scales Kafka to 0 at t=150s for 60s (breaker + Redis fallback);
--chaos rollout restarts the api Deployment at t=150s (rolling update).
Results go to benchmarks/results/sis4-NAME/.
"""
import argparse
import json
import os
import subprocess
import threading
import time

NS = "counters"
ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))


def sh(cmd, check=False):
    r = subprocess.run(cmd, shell=True, capture_output=True, text=True)
    if check and r.returncode:
        raise RuntimeError(f"{cmd}: {r.stderr}")
    return r.stdout


def pods(app):
    out = sh(f"kubectl -n {NS} get pods -l app={app} --field-selector=status.phase=Running -o jsonpath='{{.items[*].metadata.name}}'")
    return out.split()


def expvars(pod):
    try:
        return json.loads(sh(f"kubectl get --raw /api/v1/namespaces/{NS}/pods/{pod}:8080/proxy/debug/vars"))
    except json.JSONDecodeError:
        return {}


def throttling(pod):
    stat = {}
    for line in sh(f"kubectl -n {NS} exec {pod} -c api -- cat /sys/fs/cgroup/cpu.stat").splitlines():
        k, _, v = line.partition(" ")
        if v.isdigit():
            stat[k] = int(v)
    return stat


def consumer_lag():
    out = sh(f"kubectl -n {NS} exec kafka-0 -- /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:9092 --describe --group counters-consumer 2>/dev/null")
    lag = 0
    for line in out.splitlines():
        parts = line.split()
        if len(parts) > 5 and parts[0] == "counters-consumer" and parts[5].isdigit():
            lag += int(parts[5])
    return lag


APP_KEYS = ("cache_hits", "cache_misses", "cache_errors", "kafka_published_events", "kafka_fallback_events", "breaker_opened")


def sampler(samples, stop, t0):
    while not stop.is_set():
        t = round(time.time() - t0)
        hpa = json.loads(sh(f"kubectl -n {NS} get hpa api -o json") or "{}")
        status = hpa.get("status", {})
        cpu = None
        for m in status.get("currentMetrics") or []:
            cpu = m.get("resource", {}).get("current", {}).get("averageUtilization")
        top = {}
        for line in sh(f"kubectl -n {NS} top pods --no-headers").splitlines():
            name, c, m = line.split()[:3]
            top[name] = {"cpu_m": int(c.rstrip("m")), "mem_mi": int(m.rstrip("Mi"))}
        app = {k: 0 for k in APP_KEYS}
        for p in pods("api"):
            v = expvars(p)
            for k in APP_KEYS:
                app[k] += v.get(k, 0)
        cons = {"consumer_applied_events": 0, "consumer_retries": 0}
        for p in pods("consumer"):
            v = expvars(p)
            for k in cons:
                cons[k] += v.get(k, 0)
        s = {"t": t, "replicas": status.get("currentReplicas"), "desired": status.get("desiredReplicas"),
             "hpa_cpu_pct": cpu, "lag": consumer_lag(), "top": top, "app": app, "consumer": cons}
        samples.append(s)
        print(f"t={t:4d}s replicas={s['replicas']}/{s['desired']} cpu={cpu}% lag={s['lag']} "
              f"hits={app['cache_hits']} miss={app['cache_misses']} fallback={app['kafka_fallback_events']}", flush=True)
        stop.wait(5)


def chaos(kind, stop, t0):
    if kind == "none":
        return
    while time.time() - t0 < 150:
        if stop.wait(1):
            return
    if kind == "kafka":
        print(">>> chaos: kafka scaled to 0", flush=True)
        sh(f"kubectl -n {NS} scale statefulset kafka --replicas=0")
        stop.wait(60)
        print(">>> chaos: kafka scaled back to 1", flush=True)
        sh(f"kubectl -n {NS} scale statefulset kafka --replicas=1")
    elif kind == "rollout":
        # Rolling update under load: probes + preStop + graceful shutdown
        # should give zero failed requests.
        print(">>> chaos: rollout restart deploy/api", flush=True)
        sh(f"kubectl -n {NS} rollout restart deploy/api")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("name")
    ap.add_argument("--peak", type=int, default=1500)
    ap.add_argument("--chaos", default="none", choices=["none", "kafka", "rollout"])
    args = ap.parse_args()
    out = os.path.join(ROOT, "benchmarks", "results", f"sis4-{args.name}")
    os.makedirs(out, exist_ok=True)

    sh(f"kubectl -n {NS} delete job k6 --ignore-not-found --wait=true")
    # Same start for every run: empty Redis (dedup keys, cache) and fresh expvar.
    sh(f"kubectl -n {NS} exec redis-0 -- redis-cli flushall")
    sh(f"kubectl -n {NS} rollout restart deploy/api deploy/consumer")
    sh(f"kubectl -n {NS} rollout status deploy/api deploy/consumer --timeout=180s")
    sh(f"kubectl -n {NS} create configmap k6-script --from-file={ROOT}/benchmarks/sis4/load.js -o yaml --dry-run=client | kubectl apply -f -", check=True)
    api = pods("api")
    thr_before = {p: throttling(p) for p in api}
    job = {
        "apiVersion": "batch/v1", "kind": "Job", "metadata": {"name": "k6", "namespace": NS},
        "spec": {"backoffLimit": 0, "template": {"spec": {
            "restartPolicy": "Never",
            "volumes": [{"name": "s", "configMap": {"name": "k6-script"}}],
            "containers": [{
                "name": "k6", "image": "grafana/k6:1.4.2",
                "command": ["sh", "-c", "k6 run --quiet --summary-export=/tmp/s.json /s/load.js >/tmp/out.txt 2>&1; echo ===SUMMARY===; cat /tmp/s.json"],
                "env": [{"name": "PEAK", "value": str(args.peak)}],
                "resources": {"requests": {"cpu": "1", "memory": "256Mi"}, "limits": {"cpu": "3", "memory": "1Gi"}},
                "volumeMounts": [{"name": "s", "mountPath": "/s"}],
            }]}}},
    }
    subprocess.run(["kubectl", "apply", "-f", "-"], input=json.dumps(job), text=True, check=True, capture_output=True)
    sh(f"kubectl -n {NS} wait --for=condition=ready pod -l job-name=k6 --timeout=300s")
    t0 = time.time()
    samples, stop = [], threading.Event()
    threads = [threading.Thread(target=sampler, args=(samples, stop, t0)), threading.Thread(target=chaos, args=(args.chaos, stop, t0))]
    for th in threads:
        th.start()
    sh(f"kubectl -n {NS} wait --for=condition=complete job/k6 --timeout=900s")
    stop.wait(20)  # tail: watch lag drain and HPA start scaling down
    stop.set()
    for th in threads:
        th.join()
    logs = sh(f"kubectl -n {NS} logs job/k6")
    summary = json.loads(logs.split("===SUMMARY===", 1)[1])
    thr_after = {p: throttling(p) for p in pods("api")}
    thr = {"before": thr_before, "after": thr_after}
    with open(os.path.join(out, "k6-summary.json"), "w") as f:
        json.dump(summary, f, indent=1)
    with open(os.path.join(out, "samples.json"), "w") as f:
        json.dump(samples, f, indent=1)
    with open(os.path.join(out, "throttling.json"), "w") as f:
        json.dump(thr, f, indent=1)
    with open(os.path.join(out, "meta.json"), "w") as f:
        json.dump({"peak": args.peak, "chaos": args.chaos, "config": json.loads(sh(f"kubectl -n {NS} get cm counters-config -o json"))["data"]}, f, indent=1)
    m = summary["metrics"]
    for op in ("read", "views"):
        d = m.get(f"http_req_duration{{op:{op}}}", {})
        fl = m.get(f"http_req_failed{{op:{op}}}", {})
        print(op, {k: round(v, 2) for k, v in d.items() if isinstance(v, (int, float))}, "failed", fl.get("value"))
    print("iterations", m["iterations"]["count"], "rps", round(m["iterations"]["rate"], 1),
          "dropped", m.get("dropped_iterations", {}).get("count", 0))


if __name__ == "__main__":
    main()
