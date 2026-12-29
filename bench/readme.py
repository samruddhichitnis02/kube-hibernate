"""Fills README.tmpl.md with numbers from results/summary.json.

A placeholder looks like {{policies/tiered/bursty/ttft_p50/mean|secs}}. Adding |range to a
metric that has several runs also prints the lowest and highest run. The template itself
holds no measured number, so every number in README.md comes from a results file.
"""
import json
import os
import re

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def secs(v):
    return f"{v * 1000:.0f} ms" if v < 0.9995 else f"{v:.1f} s" if v < 100 else f"{v:.0f} s"


FORMATS = {"secs": secs, "int": lambda v: f"{v:,.0f}", "f1": lambda v: f"{v:.1f}", "f2": lambda v: f"{v:.2f}",
           "pct": lambda v: f"{v:.0f}%", "pct1": lambda v: f"{v:.1f}%", "gib": lambda v: f"{v / 1024:.1f} GiB"}


def lookup(data, path):
    for key in path.split("/"):
        data = data[key]
    return data


def render(template, data):
    def sub(m):
        path, fmt, *rest = m[1].split("|")
        f, v = FORMATS[fmt], lookup(data, path)
        if not rest:
            return f(v)
        lo, hi, mean = f(v["min"]), f(v["max"]), f(v["mean"])
        return mean if lo == hi == mean else f"{mean} ({lo} to {hi})"
    template = re.sub(r"@@TABLE (\w+)@@", lambda m: table(data, m[1]), template)
    return re.sub(r"\{\{([^{}]+)\}\}", sub, template)


TABLE = [("Requests answered", "ok_pct", "pct1"), ("Failed or rejected requests", "failed", "f1"), ("First word within `2 s`, of all requests", "fast_pct", "pct1"),
         ("First word, P50", "ttft_p50", "secs"), ("First word, P99", "ttft_p99", "secs"), ("Full answer, P99", "e2e_p99", "secs"),
         ("Wake-ups from WARM", "wakes_warm", "f1"), ("Starts from COLD", "wakes_cold", "f1"), ("Wake-up time from WARM, median", "wake_warm_p50", "secs"),
         ("Start time from COLD, median", "wake_cold_p50", "secs"), ("Answered requests per second", "throughput_rps", "f2"),
         ("Mean GPU memory in use", "gpu_mean_mib", "gib"), ("GPU cost", "gpu_gib_s", "int")]


def table(data, workload):
    """All metrics of one workload, one column per policy."""
    cols = [data["policies"][p][workload] for p in ("always-on", "scale-to-zero", "swap", "tiered")]
    return "\n".join("| " + " | ".join([name, *(render("{{x|%s|range}}" % fmt, {"x": c[m]}) if m in c else "–" for c in cols)]) + " |" for name, m, fmt in TABLE)


def main():
    with open(f"{ROOT}/results/summary.json", encoding="utf8") as f:
        data = json.load(f)
    with open(f"{ROOT}/README.tmpl.md", encoding="utf8") as f:
        text = render(f.read(), data)
    with open(f"{ROOT}/README.md", "w", encoding="utf8", newline="\n") as f:
        f.write(text)


if __name__ == "__main__":
    main()
