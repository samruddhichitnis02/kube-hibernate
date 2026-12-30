"""Turns raw run files into results/summary.json and results/*.csv. Every README number comes from here."""
import csv
import glob
import gzip
import json
import os
import statistics as st
from datetime import datetime

import numpy as np

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
RUNS = os.environ.get("KH_RESULTS") or os.path.join(ROOT, "results", "runs")
OUT = os.path.join(ROOT, "results")
OLD_RULE = os.path.join(OUT, "runs_old_rule")  # HOT/WARM/COLD runs with the earlier rule for full RAM
MOST_POPULAR = "qwen2.5-0.5b"
POLICIES = ["always-on", "scale-to-zero", "swap", "tiered"]
PHASES = ["scheduling", "container_start", "process_init", "weight_loading", "engine_init", "server_ready", "first_token"]
FAST = 2.0  # seconds; "fast answer" limit for the first token


def rows(path, name):
    f = os.path.join(path, name + ".jsonl.gz")
    if not os.path.exists(f):
        return []
    with gzip.open(f, "rt") as h:
        return [json.loads(x) for x in h]


def load(path):
    with open(os.path.join(path, "meta.json")) as f:
        meta = json.load(f)
    return {"path": path, "meta": meta, "requests": rows(path, "requests"), "events": rows(path, "events"), "samples": rows(path, "samples")}


def runs(pattern, root=None):
    return [load(os.path.dirname(p)) for p in sorted(glob.glob(os.path.join(root or RUNS, pattern, "meta.json")))]


def pct(v, p):
    return float(np.percentile(v, p)) if len(v) else None


def integral(samples, start, end, f):
    """Time integral of f over [start, end], holding each sample until the next one."""
    total, pts = 0.0, [(s["t"], f(s)) for s in samples]
    for (t0, v), (t1, _) in zip(pts, pts[1:]):
        total += v * max(0.0, min(t1, end) - max(t0, start))
    return total


def wakeups(run):
    """(tier, seconds) of each finished wake-up during a run."""
    return [("COLD" if e["from"] == "Starting" else "WARM", e["seconds"], e["model"]) for e in run["events"] if e["to"] == "Hot" and e["from"] in ("Starting", "Waking")]


def run_metrics(run):
    m, rq = run["meta"], run["requests"]
    ok = [r for r in rq if r["ok"]]
    ttft, e2e, w = [r["ttft"] for r in ok if r["ttft"] is not None], [r["e2e"] for r in ok], wakeups(run)
    end = m["start"] + m["duration"]
    gpu = integral(run["samples"], m["start"], end, lambda s: s["gpu_mib"])
    held = integral(run["samples"], m["start"], end, lambda s: sum(x[1] for x in s["models"].values()))
    out = {
        "requests": len(rq), "ok": len(ok), "ok_pct": 100 * len(ok) / len(rq), "failed": len(rq) - len(ok), "failed_pct": 100 * (len(rq) - len(ok)) / len(rq),
        "retried": sum(r.get("retries", 0) > 0 for r in rq),
        "fast_pct": 100 * sum(t <= FAST for t in ttft) / len(rq),
        "ttft_p50": pct(ttft, 50), "ttft_p95": pct(ttft, 95), "ttft_p99": pct(ttft, 99), "ttft_mean": st.mean(ttft) if ttft else None,
        "e2e_p50": pct(e2e, 50), "e2e_p95": pct(e2e, 95), "e2e_p99": pct(e2e, 99),
        "wakes_warm": sum(x[0] == "WARM" for x in w), "wakes_cold": sum(x[0] == "COLD" for x in w),
        "gpu_gib_s": gpu / 1024, "gpu_mean_mib": gpu / m["duration"], "held_gib_s": held / 1024, "held_mean_mib": held / m["duration"],
        "throughput_rps": len(ok) / (m["end"] - m["start"]), "tokens_per_s": sum(r.get("tokens") or 0 for r in ok) / (m["end"] - m["start"]),
    }
    for t in ("WARM", "COLD"):
        s = [x[1] for x in w if x[0] == t]
        out[f"wake_{t.lower()}_p50"] = pct(s, 50)
    return out


def spread(values):
    v = [x for x in values if x is not None]
    return {"mean": st.mean(v), "min": min(v), "max": max(v), "runs": v} if v else None


def combine(list_of_metrics):
    return {k: s for k in list_of_metrics[0] if (s := spread([m[k] for m in list_of_metrics]))}


def replay_test(name, key):
    """Pod-kill and rolling-update runs."""
    out = []
    for r in runs(f"{name}/*"):
        at, rq = r["meta"]["extra"][key], r["requests"]
        hot = [e for e in r["events"] if e["to"] == "Hot" and e["from"] == "Starting"]
        t_hot = min((datetime.fromisoformat(e["time"]).timestamp() for e in hot), default=None)
        out.append({"requests": len(rq), "failed": sum(not x["ok"] for x in rq), "retried": sum(x.get("retries", 0) > 0 for x in rq),
                    "recovery_s": t_hot - at if t_hot else None, "ttft_max": max((x["ttft"] or 0) for x in rq), "ttft_p50": pct([x["ttft"] for x in rq if x["ttft"]], 50)})
    return {**combine(out), "n": len(out), "failed_total": sum(x["failed"] for x in out), "requests_total": sum(x["requests"] for x in out)} if out else None


def ram_stops(run):
    """Stops that made room in RAM. For each one: did the rule have several WARM models to choose from?"""
    out = {"stops": 0, "with_choice": 0, "popular": 0, "popular_with_choice": 0}
    for e in run["events"]:
        if e["to"] != "Stopping" or "needed by" not in e.get("reason", ""):
            continue
        t = datetime.fromisoformat(e["time"]).timestamp()
        before = [s for s in run["samples"] if s["t"] < t - 0.05]
        if not before:
            continue
        # A sample holds [state, GPU, RAM, waiting, in flight]. Models with waiting requests are never stopped.
        choice = sum(m[0] == "Warm" and m[3] == 0 for m in before[-1]["models"].values()) > 1
        popular = e["model"] == MOST_POPULAR
        for k, hit in (("stops", True), ("with_choice", choice), ("popular", popular), ("popular_with_choice", popular and choice)):
            out[k] += hit
    return out


def compare_rules():
    """HOT/WARM/COLD with the earlier rule (longest unused) and the current one (least popular)."""
    out = {}
    for rule, root in (("old", OLD_RULE), ("new", RUNS)):
        groups = {"exp1_bursty": runs("policies/tiered/bursty/*", root), "exp1_switching": runs("policies/tiered/switching/*", root)}
        for t in ("3s", "15s", "45s", "120s"):
            groups[f"sweep_{t}"] = runs(f"sweep/tiered-{t}/bursty/*", root)
        groups["all_bursty"] = [r for g, rs in groups.items() if g != "exp1_switching" for r in rs]
        out[rule] = {g: {**{k: v for k, v in combine([run_metrics(r) for r in rs]).items() if k in ("fast_pct", "ttft_p50", "ttft_p99", "wake_cold_p50")},
                         "n": len(rs), "ram": {k: sum(x[k] for x in map(ram_stops, rs)) for k in ("stops", "with_choice", "popular", "popular_with_choice")}}
                     for g, rs in groups.items() if rs}
    return out


def summarize():
    s = {"policies": {}, "sweep": {}, "coldstart": {}, "wake": {}}
    for p in POLICIES:
        for w in ("bursty", "switching"):
            if ms := [run_metrics(r) for r in runs(f"policies/{p}/{w}/*")]:
                s["policies"].setdefault(p, {})[w] = {**combine(ms), "n": len(ms)}
    for d in sorted(glob.glob(os.path.join(RUNS, "sweep", "*"))):
        name = os.path.basename(d)
        if ms := [run_metrics(r) for r in runs(f"sweep/{name}/bursty/*")]:
            s["sweep"][name] = {**combine(ms), "n": len(ms)}
    for loader in ("auto", "runai_streamer"):
        rs = runs(f"coldstart/{loader}/*/*")
        if not rs:
            continue
        ph = [r["meta"]["phases"] for r in rs]
        s["coldstart"][loader] = {"n": len(rs), "total": spread([r["meta"]["ttft"] for r in rs]),
                                  "phases": {k: spread([x[k] for x in ph if k in x]) for k in PHASES},
                                  "by_model": {m: {k: spread([r["meta"]["phases"][k] for r in rs if r["meta"]["model"] == m]) for k in ("weight_loading",)} for m in sorted({r["meta"]["model"] for r in rs})}}
    every_wake, every_ttft = [], []
    for r in runs("wake/*"):
        w = [x[1] for x in wakeups(r) if x[0] == "WARM"]
        t = [x["ttft"] for x in r["requests"] if x["ok"] and x["tier"] == "WARM"]
        every_wake, every_ttft = every_wake + w, every_ttft + t
        s["wake"][r["meta"]["model"]] = {"n": len(w), "wake_p50": pct(w, 50), "wake_p99": pct(w, 99), "ttft_p50": pct(t, 50), "ttft_p99": pct(t, 99)}
    if every_wake:
        s["wake"]["all"] = {"n": len(every_wake), "wake_p50": pct(every_wake, 50), "wake_p99": pct(every_wake, 99), "wake_max": max(every_wake),
                            "ttft_p50": pct(every_ttft, 50), "ttft_p99": pct(every_ttft, 99)}
    s["podkill"], s["rollout"] = replay_test("podkill", "killed_at"), replay_test("rollout", "patched_at")
    s["ram_rule"] = compare_rules()
    return s


def main():
    s = summarize()
    os.makedirs(OUT, exist_ok=True)
    with open(os.path.join(OUT, "summary.json"), "w", newline="\n") as f:
        json.dump(s, f, indent=1)
    with open(os.path.join(OUT, "policies.csv"), "w", newline="") as f:
        w = csv.writer(f, lineterminator="\n")
        w.writerow(["experiment", "setting", "workload", "metric", "mean", "min", "max", "runs"])
        for exp in ("policies", "sweep"):
            for name, v in s[exp].items():
                for wl, m in (v.items() if exp == "policies" else [("bursty", v)]):
                    for k, x in m.items():
                        if isinstance(x, dict):
                            w.writerow([exp, name, wl, k, *(round(x[c], 4) for c in ("mean", "min", "max")), len(x["runs"])])
    return s


if __name__ == "__main__":
    main()
