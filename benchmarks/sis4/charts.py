#!/usr/bin/env python3
"""Charts and summary table for the SIS4 report (needs matplotlib).

  python3 benchmarks/sis4/charts.py baseline kafka-chaos ...
Writes docs/sis4/<run>-*.png and prints a Markdown summary table.
"""
import json
import os
import sys

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
OUT = os.path.join(ROOT, "docs", "sis4")


def load(run):
    d = os.path.join(ROOT, "benchmarks", "results", f"sis4-{run}")
    with open(os.path.join(d, "samples.json")) as f:
        samples = json.load(f)
    with open(os.path.join(d, "k6-summary.json")) as f:
        summary = json.load(f)
    with open(os.path.join(d, "meta.json")) as f:
        meta = json.load(f)
    return samples, summary, meta


def chart(run, samples, meta):
    t = [s["t"] for s in samples]
    fig, axes = plt.subplots(3, 1, figsize=(8, 7.5), sharex=True)
    ax = axes[0]
    ax.step(t, [s["replicas"] or 0 for s in samples], where="post", color="#2563eb", label="api replicas")
    ax.set_ylabel("replicas")
    ax2 = ax.twinx()
    ax2.plot(t, [s["hpa_cpu_pct"] or 0 for s in samples], color="#f97316", label="HPA CPU % of request")
    ax2.axhline(70, color="#f97316", ls=":", lw=1)
    ax2.set_ylabel("CPU % of request")
    ax.set_title(f"{run}: HPA (target 70%)")
    ax.legend(loc="upper left", fontsize=8)
    ax2.legend(loc="upper right", fontsize=8)

    ax = axes[1]
    pg = [s["top"].get("postgres-0", {}).get("cpu_m", 0) for s in samples]
    api = [sum(v["cpu_m"] for k, v in s["top"].items() if k.startswith("api-")) for s in samples]
    redis = [s["top"].get("redis-0", {}).get("cpu_m", 0) for s in samples]
    kafka = [s["top"].get("kafka-0", {}).get("cpu_m", 0) for s in samples]
    cons = [sum(v["cpu_m"] for k, v in s["top"].items() if k.startswith("consumer-")) for s in samples]
    for ys, label in ((api, "api (all pods)"), (pg, "postgres"), (redis, "redis"), (kafka, "kafka"), (cons, "consumers")):
        ax.plot(t, ys, label=label)
    ax.axhline(1000, color="grey", ls=":", lw=1)
    ax.set_ylabel("CPU, millicores")
    ax.set_title("CPU by component (metrics-server)")
    ax.legend(fontsize=8, ncol=3)

    ax = axes[2]
    ax.plot(t, [s["lag"] for s in samples], color="#7c3aed", label="Kafka consumer lag, events")
    fb = [s["app"]["kafka_fallback_events"] for s in samples]
    if any(fb):
        ax.plot(t, fb, color="#dc2626", label="fallback to Redis (cumulative)")
    ax.set_ylabel("events")
    ax.set_xlabel("seconds since load start")
    ax.legend(fontsize=8)
    if meta["chaos"] == "kafka":
        for a in axes:
            a.axvspan(150, 210, color="#fecaca", alpha=0.5)
    fig.tight_layout()
    os.makedirs(OUT, exist_ok=True)
    path = os.path.join(OUT, f"{run}.png")
    fig.savefig(path, dpi=130)
    plt.close(fig)
    return path


def row(run, samples, summary, meta):
    m = summary["metrics"]
    out = [run, str(meta["peak"]), meta["chaos"], f'{m["iterations"]["rate"]:.0f}', str(m.get("dropped_iterations", {}).get("count", 0))]
    for op in ("read", "views"):
        d = m.get(f"http_req_duration{{op:{op}}}", {})
        fl = m.get(f"http_req_failed{{op:{op}}}", {})
        out += [f'{d.get("med", 0):.1f}', f'{d.get("p(95)", 0):.1f}', f'{d.get("p(99)", 0):.1f}', f'{100 * fl.get("value", 0):.2f}%']
    last = samples[-1]["app"]
    total = last["cache_hits"] + last["cache_misses"]
    out.append(f'{100 * last["cache_hits"] / total:.0f}%' if total else "-")
    out.append(str(max(s["replicas"] or 0 for s in samples)))
    out.append(str(max(s["lag"] for s in samples)))
    return "| " + " | ".join(out) + " |"


def main():
    print("| run | peak RPS | chaos | avg RPS | dropped | read p50 | read p95 | read p99 | read err | views p50 | views p95 | views p99 | views err | cache hit | max pods | max lag |")
    print("|" + "---|" * 16)
    for run in sys.argv[1:]:
        samples, summary, meta = load(run)
        chart(run, samples, meta)
        print(row(run, samples, summary, meta))


if __name__ == "__main__":
    main()
