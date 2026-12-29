"""Runs the experiments on the real cluster. Finished runs are skipped, so it can be restarted.

  python bench/run.py all | policies | sweep | coldstart | wake | rollout | podkill | e2e
"""
import argparse
import asyncio
import gzip
import json
import os
import shutil
import sys
import time

import cluster as k
from client import one, replay
from workload import MODELS, Request, WORKLOADS, build

RES = os.environ.get("KH_RESULTS") or os.path.join(k.ROOT, "results", "runs")
SEEDS = (1, 2, 3)
POLICIES = ("always-on", "scale-to-zero", "swap", "tiered")
# The most popular models get priority; only always-on uses it, to choose which models stay loaded.
ALWAYS_ON_PRIORITY = {m: len(MODELS) - i for i, m in enumerate(MODELS)}


def log(*a):
    print(time.strftime("%H:%M:%S"), *a, flush=True)


def done(path):
    return os.path.exists(os.path.join(RES, path, "meta.json"))


def save(path, meta, requests=None, events=None, samples=None):
    d = os.path.join(RES, path)
    tmp = d + ".tmp"
    shutil.rmtree(tmp, ignore_errors=True)
    os.makedirs(tmp)
    for name, rows in (("requests", requests), ("events", events), ("samples", samples)):
        if rows is not None:
            with gzip.open(os.path.join(tmp, name + ".jsonl.gz"), "wt") as f:
                f.writelines(json.dumps(r) + "\n" for r in rows)
    with open(os.path.join(tmp, "meta.json"), "w") as f:
        json.dump(meta, f, indent=1)
    shutil.rmtree(d, ignore_errors=True)
    os.rename(tmp, d)  # a run is either complete or absent


def record(path, reqs, meta, side=None):
    """One measured run. A run during which the machine was suspended is repeated."""
    for attempt in range(3):
        seq, s = k.last_seq(), k.Sampler()
        s.start()
        time.sleep(1.2)  # a few samples before the first request
        recs, wall0, wall1, drift, extra = asyncio.run(replay(reqs, side))
        time.sleep(1)
        samples = s.finish()
        events = k.api(f"/internal/events?after={seq}")
        if drift > 2:
            log(f"  machine was suspended for {drift:.0f} s; repeating the run")
            continue
        ok = sum(r["ok"] for r in recs)
        meta = {**meta, "start": wall0, "end": wall1, "drift_s": round(drift, 3), "requests": len(recs), "ok": ok, "extra": extra, "attempt": attempt}
        save(path, meta, recs, events, samples)
        t = sorted(r["ttft"] for r in recs if r["ttft"])
        log(f"  {path}: {ok}/{len(recs)} ok, TTFT p50 {t[len(t) // 2]:.2f}s p99 {t[int(len(t) * .99)]:.2f}s" if t else f"  {path}: 0 ok")
        return
    raise RuntimeError("the machine was suspended in three attempts")


def warm_request(model):
    async def go():
        import aiohttp
        async with aiohttp.ClientSession() as s:
            return await one(s, Request(0, 0, model, "Say hi.", 8), time.monotonic(), timeout=300)
    r = asyncio.run(go())
    if not r["ok"]:
        raise RuntimeError(f"priming {model} failed: {r}")
    return r


def prime(mode):
    """Bring the cluster to the policy's steady state, so runs do not measure the very first boot."""
    if mode == "always-on":
        k.wait_for("pinned models hot", lambda: sum(s["hot"] for s in k.state().values()) == 2, 400)
        return
    # Least popular first, so the popular models are the most recently used ones.
    for m in reversed(MODELS):
        warm_request(m)


def policy_block(prefix, mode, workloads, hot_idle="15s", warm_idle="120s"):
    todo = [(w, s) for w in workloads for s in SEEDS if not done(f"{prefix}/{w}/seed{s}")]
    if not todo:
        return
    log(f"== {prefix}: {len(todo)} run(s)")
    conf = k.set_policy(mode=mode)
    k.reset({"hotIdleTimeout": hot_idle, "warmIdleTimeout": warm_idle})
    if mode == "always-on":
        for m, p in ALWAYS_ON_PRIORITY.items():
            k.kubectl("patch", "md", k.NAMES[m], "--type=merge", "-p", json.dumps({"spec": {"priority": p}}))
    prime(mode)
    for w, s in todo:
        record(f"{prefix}/{w}/seed{s}", build(w, s), {"policy": mode, "workload": w, "seed": s, "hot_idle": hot_idle, "warm_idle": warm_idle,
                                                      "duration": WORKLOADS[w][1], "config": conf})


def policies():
    for p in POLICIES:
        policy_block(f"policies/{p}", p, ("bursty", "switching"))


def sweep():
    # 15 s is also the value of the policy comparison. It is measured again here, so that all
    # points of the sweep come from the same session.
    for hot in ("3s", "45s", "120s", "15s"):
        policy_block(f"sweep/tiered-{hot}", "tiered", ("bursty",), hot_idle=hot)
    for hot in ("45s", "120s", "15s"):
        policy_block(f"sweep/scale-to-zero-{hot}", "scale-to-zero", ("bursty",), hot_idle=hot)


def drop_from_page_cache(path):
    """Makes the next read of these files come from the disk."""
    for f in os.listdir(path):
        fd = os.open(os.path.join(path, f), os.O_RDONLY)
        os.fsync(fd)
        os.posix_fadvise(fd, 0, 0, os.POSIX_FADV_DONTNEED)
        os.close(fd)


def coldstart():
    """Cold starts one model at a time: default loader against Run:ai Model Streamer."""
    paths = {m["spec"]["modelName"]: m["spec"]["modelPath"] for m in k.models_yaml()}
    k.set_policy(mode="tiered")
    for rep in SEEDS:
        for model in MODELS:
            order = ("auto", "runai_streamer") if rep % 2 else ("runai_streamer", "auto")
            for loader in order:
                path = f"coldstart/{loader}/{k.NAMES[model]}/rep{rep}"
                if done(path):
                    continue
                k.reset({"loadFormat": loader}, only=[model])
                drop_from_page_cache(paths[model])
                seq = k.last_seq()
                r = warm_request(model)
                ev = [e for e in k.api(f"/internal/events?after={seq}") if e["to"] == "Hot"]
                first_token = r["ttft"] - r["queue_ms"] / 1000
                meta = {"model": model, "loader": loader, "rep": rep, "phases": {**ev[0]["phases"], "first_token": first_token}, "ttft": r["ttft"]}
                save(path, meta, [r], ev)
                log(f"  {path}: {r['ttft']:.1f}s, weights {ev[0]['phases'].get('weight_loading', 0):.2f}s")


def wake():
    """Repeated WARM wake-ups of one model, one request each."""
    for model in MODELS:
        path = f"wake/{k.NAMES[model]}"
        if done(path):
            continue
        k.set_policy(mode="tiered")
        k.reset({"hotIdleTimeout": "1s", "warmIdleTimeout": "600s"}, only=[model])
        warm_request(model)
        reqs = [Request(i, 2 + i * 3.0, model, "Say hi.", 8) for i in range(20)]
        record(path, reqs, {"model": model})


def steady(model, seconds, rate):
    import random
    rng, t, out = random.Random(7), 0.0, []
    while t < seconds:
        out.append(Request(len(out), round(t, 3), model, f"Write a few sentences about topic number {len(out)}.", rng.choice([32, 64, 96])))
        t += rng.expovariate(rate)
    return out


def rollout():
    """Change the model version while traffic runs."""
    model = MODELS[0]
    for rep in SEEDS:
        if done(f"rollout/rep{rep}"):
            continue
        k.set_policy(mode="tiered")
        k.reset(only=[model])
        warm_request(model)

        async def side(t0):
            await asyncio.sleep(max(0, t0 + 10 - time.monotonic()))
            at = time.time()
            await asyncio.to_thread(k.kubectl, "patch", "md", k.NAMES[model], "--type=merge", "-p", json.dumps({"spec": {"modelVersion": f"v2-{rep}"}}))
            return {"patched_at": at}
        record(f"rollout/rep{rep}", steady(model, 110, 1.5), {"model": model, "rep": rep}, side)


def podkill():
    """Kill the only pod of a model, without grace, while traffic runs."""
    model = MODELS[0]
    for rep in SEEDS:
        if done(f"podkill/rep{rep}"):
            continue
        k.set_policy(mode="tiered")
        k.reset(only=[model])
        warm_request(model)

        async def side(t0):
            await asyncio.sleep(max(0, t0 + 15 - time.monotonic()))
            pod = (await asyncio.to_thread(k.kubectl, "get", "pods", "-l", f"kubehibernate.io/model={k.NAMES[model]}", "-o", "name")).strip()
            at = time.time()
            await asyncio.to_thread(k.kubectl, "delete", pod, "--grace-period=0", "--force")
            return {"killed_at": at, "pod": pod}
        record(f"podkill/rep{rep}", steady(model, 90, 1.5), {"model": model, "rep": rep}, side)


def e2e():
    """Short end-to-end test: every tier, on the real cluster. Fails loudly."""
    a, b, c = MODELS[0], MODELS[1], MODELS[2]
    k.set_policy(mode="tiered")
    k.reset({"hotIdleTimeout": "5s"}, only=[a, b, c])
    r = warm_request(a)
    assert r["tier"] == "COLD", r
    r = warm_request(a)
    assert r["tier"] == "HOT" and r["ttft"] < 2, r
    k.wait_for("a sleeps", lambda: k.state()[a]["state"] == "Warm", 30)
    r = warm_request(a)
    assert r["tier"] == "WARM" and r["ttft"] < 5, r
    log("e2e passed: COLD, HOT and WARM all work through the router")


ALL = [coldstart, wake, podkill, rollout, policies, sweep]
if __name__ == "__main__":
    names = {f.__name__: f for f in ALL + [e2e]}
    ap = argparse.ArgumentParser()
    ap.add_argument("what", nargs="+", choices=["all", *names])
    a = ap.parse_args()
    for w in a.what:
        for f in ALL if w == "all" else [names[w]]:
            log("####", f.__name__)
            f()
    log("finished")
    sys.exit(0)
