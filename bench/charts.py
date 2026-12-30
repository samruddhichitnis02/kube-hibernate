"""Draws every static chart from the saved results."""
import os
from datetime import datetime

import numpy as np
from matplotlib.patches import Patch
from matplotlib.ticker import FuncFormatter

import analyze as a
from style import GRID, INK, INK2, MODEL_NAME, MOVING, PHASE, PHASE_NAME, POLICY, POLICY_NAME, STATE, plt, secs, tier_of
from workload import MODELS

OUT = os.path.join(a.ROOT, "docs", "charts")
WL = {"bursty": "Bursty traffic", "switching": "Fast switching"}
SEC = FuncFormatter(lambda v, _: f"{v:g} s" if v >= 1 else f"{v * 1000:g} ms")


def save(fig, name):
    os.makedirs(OUT, exist_ok=True)
    fig.savefig(os.path.join(OUT, name + ".png"), bbox_inches="tight", pad_inches=0.25)
    plt.close(fig)


def bars(ax, s, wl, metric, scale=1.0, log=False, label=secs):
    """One bar per policy: the mean, the spread of the runs as a line, and the value on top."""
    vals = [s["policies"][p][wl].get(metric) for p in a.POLICIES]
    for i, (p, v) in enumerate(zip(a.POLICIES, vals)):
        if not v:
            ax.text(i, ax.get_ylim()[0], "none", ha="center", va="bottom", color=INK2)
            continue
        ax.bar(i, v["mean"] * scale, 0.56, color=POLICY[p])
        ax.plot([i, i], [v["min"] * scale, v["max"] * scale], color=INK, lw=1.4, solid_capstyle="round")
        ax.annotate(label(v["mean"]), (i, v["max"] * scale), xytext=(0, 5), textcoords="offset points", ha="center", fontsize=10, color=INK)
    ax.set_xticks(range(4), [POLICY_NAME[p].replace(", ", ",\n").replace("HOT/WARM/", "HOT/WARM/\n") for p in a.POLICIES], fontsize=9.5)
    ax.grid(axis="x", visible=False)
    if log:
        ax.set_yscale("log")
        ax.yaxis.set_major_formatter(SEC)
        ax.minorticks_off()
    else:
        ax.set_ylim(0, max(v["max"] * scale for v in vals if v) * 1.18 or 1)


def ttft_cdf(s):
    fig, axes = plt.subplots(1, 2, figsize=(12, 4.6), sharey=True)
    for ax, wl in zip(axes, WL):
        for p in a.POLICIES:
            rq = [r for run in a.runs(f"policies/{p}/{wl}/*") for r in run["requests"]]
            t = np.sort([r["ttft"] for r in rq if r["ok"] and r["ttft"]])
            y = 100 * np.arange(1, len(t) + 1) / len(rq)  # failed requests keep the curve below 100 %
            ax.step(t, y, where="post", color=POLICY[p], lw=2, label=POLICY_NAME[p])
        ax.set(xscale="log", title=WL[wl], xlabel="Time to first token (log scale)", ylim=(0, 102))
        ax.xaxis.set_major_formatter(SEC)
    axes[0].set_ylabel("Share of all requests answered, %")
    fig.legend(*axes[1].get_legend_handles_labels(), loc="lower center", ncol=4, bbox_to_anchor=(.5, -.09))
    save(fig, "ttft_cdf")


def latency_bars(s):
    fig, axes = plt.subplots(2, 3, figsize=(15, 8))
    for row, wl in zip(axes, WL):
        for ax, (m, name) in zip(row, (("ttft_p50", "TTFT P50"), ("ttft_p99", "TTFT P99"), ("e2e_p99", "End-to-end P99"))):
            bars(ax, s, wl, m, log=True)
            ax.set_title(f"{name} · {WL[wl].lower()}", fontsize=12)
            lo, hi = ax.get_ylim()
            ax.set_ylim(lo, hi * 1.6)
    fig.tight_layout(h_pad=2.5)
    save(fig, "latency_bars")


def throughput_failed(s):
    fig, axes = plt.subplots(2, 3, figsize=(15, 8))
    for row, wl in zip(axes, WL):
        for ax, (m, name, lab) in zip(row, (("fast_pct", "First token within 2 s, % of all requests", lambda v: f"{v:.0f}%"), ("failed_pct", "Failed or rejected requests, %", lambda v: f"{v:.1f}%"),
                                             ("throughput_rps", "Throughput, answered requests per second", lambda v: f"{v:.2f}"))):
            bars(ax, s, wl, m, label=lab)
            ax.set_title(f"{name}\n{WL[wl].lower()}", fontsize=12)
    fig.tight_layout(h_pad=2.5)
    save(fig, "throughput_failed")


def wake_latency(s):
    data = {"WARM": [w[1] for r in a.runs("wake/*") for w in a.wakeups(r) if w[0] == "WARM"],
            "COLD": [w[1] for p in a.POLICIES for wl in WL for r in a.runs(f"policies/{p}/{wl}/*") for w in a.wakeups(r) if w[0] == "COLD"]}
    fig, ax = plt.subplots(figsize=(10, 3.4))
    rng = np.random.default_rng(0)
    for i, (t, v) in enumerate(data.items()):
        ax.scatter(v, i + rng.uniform(-.16, .16, len(v)), s=26, color=STATE[t], alpha=.55, lw=0)
        if v:
            ax.plot([np.median(v)] * 2, [i - .3, i + .3], color=INK, lw=2)
            ax.annotate(f"median {secs(float(np.median(v)))}", (np.median(v), i + .3), xytext=(0, 4), textcoords="offset points", ha="center", fontsize=10)
    ax.set(xscale="log", yticks=[0, 1], ylim=(-.5, 1.65), title="Wake-up time by tier (each dot is one wake-up)", xlabel="Seconds until the model is HOT (log scale)")
    ax.set_yticklabels([f"{t}\n{len(v)} wake-ups" for t, v in data.items()])
    ax.xaxis.set_major_formatter(SEC)
    ax.grid(axis="y", visible=False)
    save(fig, "wake_latency")


def coldstart_phases(s):
    c = s["coldstart"]
    fig, ax = plt.subplots(figsize=(12, 3.6))
    names = {"auto": "Default loader", "runai_streamer": "Model Streamer"}
    for i, l in enumerate(("runai_streamer", "auto")):
        x = 0
        for ph in a.PHASES:
            v = c[l]["phases"][ph]["mean"]
            ax.barh(i, v, 0.5, left=x, color=PHASE[ph], edgecolor="white", lw=1.5)
            if v > 2:
                ax.text(x + v / 2, i, f"{v:.1f}", ha="center", va="center", color="white", fontsize=10, fontweight="semibold")
            x += v
        ax.text(x + .6, i, secs(x), va="center", fontweight="semibold")
    ax.set_yticks([0, 1], [names["runai_streamer"], names["auto"]])
    ax.set(xlabel="Seconds since the request for a COLD model", title="Where the time of a cold start goes (mean)", ylim=(-.5, 1.5))
    ax.grid(axis="y", visible=False)
    ax.legend(handles=[Patch(color=PHASE[p], label=PHASE_NAME[p]) for p in a.PHASES], loc="upper center", bbox_to_anchor=(.45, -.2), ncol=4, fontsize=9.5)
    save(fig, "coldstart_phases")


def weight_loading(s):
    fig, ax = plt.subplots(figsize=(10, 3.8))
    c = s["coldstart"]
    for k, (l, col, name) in enumerate((("auto", "#7d7c78", "Default loader"), ("runai_streamer", "#f47230", "Model Streamer"))):
        for i, m in enumerate(MODELS):
            v = c[l]["by_model"][m]["weight_loading"]
            x = i + (k - .5) * .34
            ax.bar(x, v["mean"], .3, color=col, label=name if i == 0 else None)
            ax.plot([x, x], [v["min"], v["max"]], color=INK, lw=1.4)
            ax.annotate(f"{v['mean']:.1f}", (x, v["max"]), xytext=(0, 4), textcoords="offset points", ha="center", fontsize=10)
    ax.set_xticks(range(4), [MODEL_NAME[m] for m in MODELS])
    ax.set(ylabel="Seconds", title="Weight loading only, files read from disk")
    ax.grid(axis="x", visible=False)
    ax.legend(loc="upper left", bbox_to_anchor=(1, 1))
    save(fig, "weight_loading")


def gpu_over_time(s, seed=1):
    fig, axes = plt.subplots(4, 1, figsize=(12, 9), sharex=True, sharey=True)
    for ax, p in zip(axes, a.POLICIES):
        run = a.load(os.path.join(a.RUNS, f"policies/{p}/bursty/seed{seed}"))
        t = [x["t"] - run["meta"]["start"] for x in run["samples"]]
        g = [x["gpu_mib"] / 1024 for x in run["samples"]]
        ax.fill_between(t, g, color=POLICY[p], alpha=.18, lw=0)
        ax.plot(t, g, color=POLICY[p], lw=1.8)
        ax.axhline(6, color=INK2, lw=1, ls=(0, (4, 3)))
        ax.set_title(f"{POLICY_NAME[p]} · mean {run_mean(run):.1f} GiB", fontsize=12, pad=6)
        ax.set(ylim=(0, 6.5), xlim=(0, run["meta"]["duration"]), ylabel="GiB")
    axes[-1].set_xlabel("Seconds (same traffic for every policy; dashed line: 6 GB GPU)")
    fig.tight_layout()
    save(fig, "gpu_over_time")


def run_mean(run):
    return a.run_metrics(run)["gpu_mean_mib"] / 1024


def spans(run):
    """{model: [(from, to, state)]}, rebuilt from the samples and events of a run."""
    m = run["meta"]
    t0, end = m["start"], max(m["end"], m["start"] + m.get("duration", 0))
    out = {}
    for model, v in run["samples"][0]["models"].items():
        cur, since, seg = v[0], 0.0, []
        for e in run["events"]:
            if e["model"] != model or e["from"] == e["to"]:
                continue
            t = datetime.fromisoformat(e["time"]).timestamp() - t0
            seg.append((since, max(t, since), cur))
            cur, since = e["to"], max(t, since)
        seg.append((since, end - t0, cur))
        out[model] = [x for x in seg if x[1] > x[0]]
    return out


def state_timeline(s, seed=1):
    fig, axes = plt.subplots(4, 1, figsize=(12, 10), sharex=True)
    for ax, p in zip(axes, a.POLICIES):
        run = a.load(os.path.join(a.RUNS, f"policies/{p}/bursty/seed{seed}"))
        sp = spans(run)
        for i, m in enumerate(MODELS):
            for x0, x1, st in sp.get(m, []):
                ax.barh(-i, x1 - x0, .62, left=x0, color=STATE[tier_of(st)], alpha=.45 if st in MOVING else 1, hatch="////" if st in MOVING else None, edgecolor="white", lw=0)
            for r in run["requests"]:
                if r["model"] == m:
                    ax.plot([r["t_send"]] * 2, [-i - .46, -i - .34], color=INK if r["ok"] else "#d9569b", lw=.8)
        ax.set_yticks([-i for i in range(4)], [MODEL_NAME[m] for m in MODELS], fontsize=9.5)
        ax.set_title(POLICY_NAME[p], fontsize=12, pad=6)
        ax.set_xlim(0, run["meta"]["duration"])
        ax.grid(axis="y", visible=False)
    axes[-1].set_xlabel("Seconds. Small ticks are requests (pink: failed)")
    h = [Patch(color=STATE[t], label=t) for t in STATE] + [Patch(facecolor="#b9b8b3", hatch="////", edgecolor="white", label="Moving to or from this tier")]
    fig.legend(handles=h, loc="lower center", ncol=4, bbox_to_anchor=(.5, -.02))
    fig.tight_layout(rect=(0, .02, 1, 1))
    save(fig, "state_timeline")


def wakeups_per_model(s):
    fig, axes = plt.subplots(1, 2, figsize=(13, 4.4), sharey=True)
    ps = [p for p in a.POLICIES if p != "always-on"]
    for ax, wl in zip(axes, WL):
        for k, p in enumerate(ps):
            rs = a.runs(f"policies/{p}/{wl}/*")
            for i, m in enumerate(MODELS):
                base, x = 0, i + (k - 1) * .27
                for t in ("COLD", "WARM"):
                    n = sum(w[0] == t and w[2] == m for r in rs for w in a.wakeups(r)) / max(1, len(rs))
                    ax.bar(x, n, .22, bottom=base, color=STATE[t], edgecolor="white", lw=1)
                    base += n
                ax.annotate({"scale-to-zero": "Z", "swap": "S", "tiered": "T"}[p], (x, base), xytext=(0, 3), textcoords="offset points", ha="center", fontsize=9, color=INK2)
        ax.set_xticks(range(4), [MODEL_NAME[m].replace(" Coder", "\nCoder") for m in MODELS], fontsize=9.5)
        ax.set_title(WL[wl])
        ax.grid(axis="x", visible=False)
    axes[0].set_ylabel("Wake-ups per run (mean)")
    fig.legend(handles=[Patch(color=STATE["WARM"], label="WARM wake-up"), Patch(color=STATE["COLD"], label="COLD start"), Patch(color="none", label="Z = scale-to-zero, S = swap, T = HOT/WARM/COLD")],
               loc="lower center", ncol=3, bbox_to_anchor=(.5, -.06))
    save(fig, "wakeups_per_model")


def sweep_points(s, p):
    pts = [(float(k.rsplit("-", 1)[1][:-1]), v) for k, v in s["sweep"].items() if k.rsplit("-", 1)[0] == p]
    return sorted(pts, key=lambda x: x[0])


def tradeoff(s):
    fig, ax = plt.subplots(figsize=(10, 5.4))
    for p in ("scale-to-zero", "tiered"):
        pts = sweep_points(s, p)
        ax.plot([v["gpu_gib_s"]["mean"] for _, v in pts], [v["ttft_mean"]["mean"] for _, v in pts], color=POLICY[p], lw=2, marker="o", ms=8, mec="white", mew=1.5, label=POLICY_NAME[p])
        for t, v in pts:
            below = t == 45 or (p, t) == ("scale-to-zero", 120)  # keeps the labels away from the line and the swap marker
            ax.annotate(f"{t:g} s", (v["gpu_gib_s"]["mean"], v["ttft_mean"]["mean"]), xytext=(0, -18 if below else 10), textcoords="offset points", ha="center", fontsize=9.5, color=INK2)
    v = s["policies"]["swap"]["bursty"]
    ax.plot(v["gpu_gib_s"]["mean"], v["ttft_mean"]["mean"], "D", color=POLICY["swap"], ms=11, mfc="none", mec=POLICY["swap"], mew=2, label=POLICY_NAME["swap"], ls="none")
    ax.set(ylim=(0, 75), xlabel="GPU memory held, GiB-seconds per run (lower is cheaper)", ylabel="Mean time to first token, seconds", title="Latency against GPU memory held; labels are the HOT idle timeout")
    ax.legend(loc="lower left")
    save(fig, "tradeoff")


def idle_sweep(s):
    fig, axes = plt.subplots(1, 3, figsize=(15, 4.4))
    for ax, (m, name) in zip(axes, (("ttft_p99", "TTFT P99, seconds"), ("fast_pct", "First token within 2 s, %"), ("gpu_mean_mib", "Mean GPU memory in use, GiB"))):
        k = 1 / 1024 if m == "gpu_mean_mib" else 1
        for p in ("scale-to-zero", "tiered"):
            pts = sweep_points(s, p)
            x = [t for t, _ in pts]
            ax.plot(x, [v[m]["mean"] * k for _, v in pts], color=POLICY[p], lw=2, marker="o", ms=7, mec="white", label=POLICY_NAME[p])
            for t, v in pts:
                ax.plot([t, t], [v[m]["min"] * k, v[m]["max"] * k], color=POLICY[p], lw=1.4, alpha=.6)
        ax.set(title=name, xscale="log", xlabel="HOT idle timeout")
        ax.set_xticks([3, 15, 45, 120], ["3 s", "15 s", "45 s", "120 s"])
        ax.minorticks_off()
        ax.set_ylim(bottom=0)
    axes[0].legend(loc="lower left")
    fig.tight_layout()
    save(fig, "idle_sweep")


def main():
    s = a.summarize()
    for f in (ttft_cdf, latency_bars, throughput_failed, wake_latency, coldstart_phases, weight_loading, gpu_over_time, state_timeline, wakeups_per_model, tradeoff, idle_sweep):
        try:
            f(s)
            print("ok  ", f.__name__)
        except (KeyError, FileNotFoundError, TypeError, IndexError) as e:
            print("skip", f.__name__, type(e).__name__, e)


if __name__ == "__main__":
    main()
