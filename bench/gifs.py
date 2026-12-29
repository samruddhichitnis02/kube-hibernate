"""Draws the animations from recorded runs. Nothing on screen is invented: every dot is a real request."""
import glob
import math
import os
import subprocess
import sys
from datetime import datetime
from functools import lru_cache

from PIL import Image, ImageDraw, ImageFont

import analyze as a
from charts import spans
from style import BG, GRID, INK, INK2, MODEL_NAME, MOVING, PHASE, PHASE_NAME, POLICY, POLICY_NAME, STATE, secs, tier_of
from workload import MODELS

OUT = os.path.join(a.ROOT, "docs", "gifs")
W, H, S = 960, 540, 2  # drawn at twice the size, then scaled down
FAIL = "#b8327a"


@lru_cache(None)
def font(size, bold=False):
    for n in (["Inter-SemiBold", "Inter-Bold"] if bold else ["Inter-Regular"]):
        if f := glob.glob(f"/usr/share/fonts/**/{n}.otf", recursive=True):
            return ImageFont.truetype(f[0], size * S)
    return ImageFont.truetype("DejaVuSans-Bold.ttf" if bold else "DejaVuSans.ttf", size * S)


def mix(c, d, k):
    p, q = (tuple(int(x[i:i + 2], 16) for i in (1, 3, 5)) for x in (c, d))
    return "#%02x%02x%02x" % tuple(round(u + (v - u) * k) for u, v in zip(p, q))


class Frame:
    def __init__(self, h=H):
        self.im = Image.new("RGB", (W * S, h * S), BG)
        self.d = ImageDraw.Draw(self.im)

    def text(self, x, y, s, size=14, fill=INK, bold=False, anchor="la"):
        self.d.text((x * S, y * S), str(s), font=font(size, bold), fill=fill, anchor=anchor)

    def box(self, x0, y0, x1, y1, fill=None, r=0, line=None, w=1):
        if x1 > x0 and y1 > y0:
            self.d.rounded_rectangle((x0 * S, y0 * S, x1 * S, y1 * S), min(r, (x1 - x0) / 2, (y1 - y0) / 2) * S, fill=fill, outline=line, width=round(w * S))

    def line(self, x0, y0, x1, y1, fill=GRID, w=1):
        self.d.line((x0 * S, y0 * S, x1 * S, y1 * S), fill=fill, width=max(1, round(w * S)))

    def dot(self, x, y, r, fill, ring=True):
        if ring:
            self.d.ellipse(((x - r - 1) * S, (y - r - 1) * S, (x + r + 1) * S, (y + r + 1) * S), fill=BG)
        self.d.ellipse(((x - r) * S, (y - r) * S, (x + r) * S, (y + r) * S), fill=fill)

    def done(self):
        return self.im.resize((self.im.width // S, self.im.height // S), Image.LANCZOS)


def write(name, frames, fps=12, hold=2.0):
    """Pipes frames to ffmpeg, which builds one shared palette."""
    os.makedirs(OUT, exist_ok=True)
    frames = iter(frames)
    first = next(frames)
    out = os.path.join(OUT, name + ".gif")
    p = subprocess.Popen(["ffmpeg", "-y", "-loglevel", "error", "-f", "rawvideo", "-pix_fmt", "rgb24", "-s", f"{first.width}x{first.height}", "-r", str(fps), "-i", "-",
                          "-filter_complex", f"tpad=stop_mode=clone:stop_duration={hold},split[a][b];[a]palettegen=max_colors=96:stats_mode=diff[p];[b][p]paletteuse=dither=none:diff_mode=rectangle", out], stdin=subprocess.PIPE)
    p.stdin.write(first.tobytes())
    last = first
    for f in frames:
        p.stdin.write(f.tobytes())
        last = f
    p.stdin.close()
    if p.wait():
        raise RuntimeError("ffmpeg failed")
    last.save(os.path.join(OUT, name + ".png"))  # still picture of the last frame
    print(f"{name}.gif {os.path.getsize(out) / 1e6:.1f} MB", flush=True)


def epoch(e):
    return datetime.fromisoformat(e["time"]).timestamp()


def pick(sp, t):
    for x0, x1, st in sp:
        if x0 <= t < x1:
            return st, x0
    return sp[-1][2], sp[-1][0]


def header(f, title, sub):
    f.text(32, 22, title, 21, bold=True)
    f.text(32, 52, sub, 13, INK2)


# 1 ----------------------------------------------------------------------------------------------
def cluster_replay(seed=1, speed=14, fps=12):
    run = a.load(os.path.join(a.RUNS, f"policies/tiered/bursty/seed{seed}"))
    t0, dur, sp = run["meta"]["start"], run["meta"]["duration"], spans(run)
    smp = [(x["t"] - t0, x["gpu_mib"]) for x in run["samples"]]
    cw, gap = 212, 16

    def frame(t):
        f = Frame()
        header(f, "Four models, one 6 GB GPU", f"Recorded run of the HOT/WARM/COLD policy, played {speed} times faster")
        f.text(W - 32, 22, f"{int(t) // 60}:{int(t) % 60:02d}", 21, bold=True, anchor="ra")
        for i, m in enumerate(MODELS):
            x = 32 + i * (cw + gap)
            st, since = pick(sp[m], t)
            tier = tier_of(st)
            c = STATE[tier]
            pulse = .5 + .5 * math.sin(t / speed * 9) if st in MOVING else 0
            f.box(x, 92, x + cw, 262, mix(c, BG, .86 + .06 * pulse), 12, c, 1.5 + 1.5 * pulse)
            f.text(x + 16, 108, MODEL_NAME[m], 15, bold=True)
            label = {"Starting": "STARTING", "Waking": "WAKING", "Sleeping": "GOING TO SLEEP", "Stopping": "STOPPING"}.get(st, tier)
            f.box(x + 16, 138, x + 28, 150, c, 6)
            f.text(x + 36, 136, label, 14, bold=True)
            f.text(x + 16, 162, f"for {t - since:.0f} s", 13, INK2)
            mine = [r for r in run["requests"] if r["model"] == m and r["t_send"] <= t]
            held = [r for r in mine if t < r["t_send"] + (r["ttft"] or r["e2e"])]
            busy = [r for r in mine if r["ok"] and r["t_send"] + r["ttft"] <= t < r["t_send"] + r["e2e"]]
            f.text(x + 16, 188, f"{sum(r['t_send'] + r['e2e'] <= t for r in mine)} answered", 13, INK2)
            for k in range(min(len(held), 11)):
                f.dot(x + 22 + k * 13, 222, 4.5, INK, False)
            if len(held) > 11:
                f.text(x + 22 + 11 * 13 - 3, 222, f"+{len(held) - 11}", 12, INK, True, "lm")
            for k in range(min(len(busy), 14)):
                f.dot(x + 22 + k * 13, 242, 4.5, "#008a17", False)
        f.dot(38, 281, 4.5, INK, False)
        f.text(50, 273, "waiting for the first token", 12, INK2)
        f.dot(238, 281, 4.5, "#008a17", False)
        f.text(250, 273, "answer is being written", 12, INK2)
        now = [g for u, g in smp if u <= t][-1]
        f.text(32, 312, "GPU memory", 14, bold=True)
        f.text(W - 32, 312, f"{now / 1024:.1f} of 6.0 GiB in use", 14, anchor="ra")
        f.box(32, 336, W - 32, 362, "#efeeea", 6)
        f.box(32, 336, 32 + (W - 64) * min(1, now / 6144), 362, "#4d4c48", 6)
        x0, x1, y0, y1 = 32, W - 32, 392, 500
        f.line(x0, y1, x1, y1)
        pts = [((x0 + (x1 - x0) * max(0, u) / dur) * S, (y1 - (y1 - y0) * g / 6144) * S) for u, g in smp if u <= t]
        if len(pts) > 1:
            f.d.polygon([(pts[0][0], y1 * S), *pts, (pts[-1][0], y1 * S)], fill="#e9e8e4")
            f.d.line(pts, fill="#4d4c48", width=2 * S)
        f.text(x0, 508, "GPU memory over the whole run", 12, INK2)
        return f.done()
    n = int(dur / speed * fps)
    write("cluster_replay", (frame(i * dur / n) for i in range(1, n + 1)), fps)


# 2 ----------------------------------------------------------------------------------------------
def request_journey(fps=15):
    rs = [r for run in a.runs("wake/*") for r in run["requests"] if r["ok"] and r.get("tier") == "WARM" and r.get("wake_ms")]
    r = sorted(rs, key=lambda x: x["ttft"])[len(rs) // 2]  # the median request
    wake, queue, ttft, e2e = r["wake_ms"], r["queue_ms"], r["ttft"] * 1000, r["e2e"] * 1000
    steps = [(0, "Request arrives", "The router looks up the model"), (max(1, queue - wake), "Model is WARM", "Router holds the request, operator starts the wake-up"),
             (queue, "Model is HOT", f"Weights are back on the GPU after {wake:.0f} ms"), (ttft, "First token", "The user sees the answer begin"), (e2e, "Answer complete", f"{r['tokens']} tokens written")]
    names, xs = ["User", "Router", "Operator", MODEL_NAME[r["model"]]], [110, 350, 590, 830]
    play = 8.0

    def frame(k):
        t = e2e * k
        f = Frame()
        header(f, "One request wakes a sleeping model", "The median WARM request of the wake-up test, in slow motion, with its measured times")
        f.text(W - 32, 22, f"{t:.0f} ms", 24, bold=True, anchor="ra")
        hot, waking = t >= queue, steps[1][0] <= t < queue
        c = STATE["HOT"] if hot else STATE["WARM"]
        # The request and its answer never pass through the operator, which only controls the model.
        f.line(xs[0], 112, xs[3], 112, "#dddcd7", 3)
        f.text(xs[2], 92, "path of the request and the answer", 11, INK2, anchor="mm")
        for x0, x1 in zip(xs[1:], xs[2:]):
            f.line(x0 + 70, 170, x1 - 80, 170, GRID, 3)
        for i, (x, n) in enumerate(zip(xs, names)):
            m = i == 3
            f.box(x - 78, 130, x + 78, 210, mix(c, BG, .84) if m else "#f5f4f1", 12, c if m else "#cfcec9", 2 if m else 1)
            f.text(x, 162, n, 14 if m else 15, bold=True, anchor="mm")
            f.text(x, 186, ("HOT" if hot else "WAKING" if waking else "WARM") if m else ("holds the request" if i == 1 and waking else "sends /wake_up" if i == 2 and waking else ""), 12, INK2, anchor="mm")
        if t < steps[1][0]:
            x = xs[0] + (xs[1] - xs[0]) * t / steps[1][0]
        elif waking:
            x = xs[1]
        elif t < ttft:
            x = xs[1] + (xs[3] - xs[1]) * min(1, (t - queue) / max(1, (ttft - queue) * .6))
        else:
            x = None
        if x is not None:
            f.dot(x, 112, 9, POLICY["tiered"])
        else:
            for j in range(4):
                u = ((t - ttft) / max(1, e2e - ttft) * 6 + j / 4) % 1
                f.dot(xs[3] - (xs[3] - xs[0]) * u, 112, 5, "#008a17")
        if waking:
            u = (t - steps[1][0]) / max(1, queue - steps[1][0])
            f.box(xs[3] - 60, 220, xs[3] + 60, 230, "#efeeea", 5)
            f.box(xs[3] - 60, 220, xs[3] - 60 + 120 * u, 230, STATE["HOT"], 5)
        X = lambda v: 60 + (W - 120) * v / e2e
        f.line(60, 290, W - 60, 290, "#dddcd7", 6)
        for v0, v1, col in ((0, queue, STATE["WARM"]), (queue, ttft, STATE["HOT"]), (ttft, e2e, "#008a17")):
            if t > v0:
                f.line(X(v0), 290, X(min(t, v1)), 290, col, 6)
        for i, (at, title, sub) in enumerate(steps):
            on = t >= at
            f.dot(X(at), 290, 6, INK if on else "#cfcec9")
            if on:
                y = 330 + i * 38
                f.text(60, y, f"{at:.0f} ms", 15, bold=True)
                f.text(150, y, title, 15, bold=True)
                f.text(320, y + 1, sub, 14, INK2)
        return f.done()
    n = int(play * fps)
    write("request_journey", (frame(i / n) for i in range(n + 1)), fps, 3)


# 3 ----------------------------------------------------------------------------------------------
def policy_race(seed=1, speed=14, fps=12):
    rr = {p: a.load(os.path.join(a.RUNS, f"policies/{p}/bursty/seed{seed}")) for p in a.POLICIES}
    dur = max(max(r["t_send"] + r["e2e"] for r in x["requests"]) for x in rr.values()) + 1
    sched = rr["tiered"]["meta"]["duration"]
    top, lane, x0, x1 = 92, 106, 210, 800
    lo, hi = math.log10(.02), math.log10(200)

    def frame(t):
        f = Frame()
        header(f, "Same requests, four policies", f"Each dot is one request, placed when it was sent; higher means a longer wait for the first token. {speed} times faster")
        f.text(W - 32, 22, f"{int(t)} s", 21, bold=True, anchor="ra")
        for i, p in enumerate(a.POLICIES):
            y0 = top + i * lane
            y1 = y0 + lane - 16
            Y = lambda v: y1 - (y1 - y0) * (math.log10(min(max(v, .02), 200)) - lo) / (hi - lo)
            f.box(x0, y0, x1, y1, "#f8f7f4", 4)
            for v, n in ((.1, "0.1 s"), (1, "1 s"), (10, "10 s"), (100, "100 s")):
                f.line(x0, Y(v), x1, Y(v))
                f.text(x0 - 6, Y(v), n, 9, INK2, anchor="rm")
            f.text(32, y0 + 20, POLICY_NAME[p], 14, bold=True)
            f.box(32, y0 + 44, 60, y0 + 50, POLICY[p], 3)
            f.line(x0 + (x1 - x0) * min(1, t / sched), y0, x0 + (x1 - x0) * min(1, t / sched), y1, "#bdbcb7")
            n_ok = n_fail = 0
            waits = []
            for r in rr[p]["requests"]:
                x = x0 + 4 + (x1 - x0 - 8) * r["t_send"] / sched
                if not r["ok"]:
                    if r["t_send"] + r["e2e"] <= t:
                        n_fail += 1
                        f.line(x - 2.5, y0 + 4, x + 2.5, y0 + 9, FAIL, 1.5)
                        f.line(x - 2.5, y0 + 9, x + 2.5, y0 + 4, FAIL, 1.5)
                elif r["t_send"] + r["ttft"] <= t:
                    n_ok += 1
                    waits.append(r["ttft"])
                    f.dot(x, Y(r["ttft"]), 2.6, POLICY[p], False)
                elif r["t_send"] <= t:
                    f.dot(x, Y(t - r["t_send"]), 2.6, "#c4c3be", False)
            f.text(816, y0 + 8, f"{n_ok} answered", 13, bold=True)
            f.text(816, y0 + 28, f"{n_fail} failed", 13, FAIL if n_fail else INK2)
            if waits:
                w = sorted(waits)
                f.text(816, y0 + 50, f"median {secs(w[len(w) // 2])}", 12, INK2)
                f.text(816, y0 + 67, f"worst {secs(w[-1])}", 12, INK2)
        return f.done()
    n = int(dur / speed * fps)
    write("policy_race", (frame(i * dur / n) for i in range(1, n + 1)), fps, 3)


# 4 ----------------------------------------------------------------------------------------------
def coldstart_race(speed=7, fps=12):
    s = a.summarize()["coldstart"]
    lanes = [("auto", "Default loader"), ("runai_streamer", "Model Streamer")]
    ph = {l: {k: s[l]["phases"][k]["mean"] for k in a.PHASES} for l, _ in lanes}
    total = max(sum(v.values()) for v in ph.values())
    X = lambda v: 190 + 710 * v / total

    def frame(t):
        f = Frame(440)
        header(f, "What happens during a cold start", f"Mean of {s['auto']['n']} measured starts per loader, {speed} times faster")
        f.text(W - 32, 22, f"{t:.0f} s", 21, bold=True, anchor="ra")
        for i, (l, name) in enumerate(lanes):
            y, x = 100 + i * 100, 0.0
            f.text(32, y + 14, name, 15, bold=True)
            f.box(190, y, 900, y + 46, "#f3f2ee", 5)
            now = "Ready: first token sent"
            for k in a.PHASES:
                d = ph[l][k]
                if t > x:
                    f.box(X(x), y, max(X(x), X(min(t, x + d)) - 1), y + 46, PHASE[k])
                    if t >= x + d and X(x + d) - X(x) > 34:
                        f.text((X(x) + X(x + d)) / 2, y + 23, f"{d:.1f}", 13, "#ffffff", True, "mm")
                    if t < x + d:
                        now = PHASE_NAME[k]
                x += d
            f.text(190, y + 54, now + (f" after {secs(x)}" if t >= x else ""), 13, INK2)
        for i, k in enumerate(a.PHASES):
            cx, cy = 32 + (i % 3) * 300, 322 + (i // 3) * 30
            f.box(cx, cy, cx + 14, cy + 14, PHASE[k], 3)
            f.text(cx + 22, cy - 1, PHASE_NAME[k], 13)
        return f.done()
    n = int((total + 1) / speed * fps)
    write("coldstart_race", (frame(i * (total + 1) / n) for i in range(1, n + 1)), fps, 3)


# 5, 6 -------------------------------------------------------------------------------------------
def incident(name, folder, key, title, mark, speed=9, fps=12):
    run = a.load(os.path.join(a.RUNS, folder))
    m, t0 = run["meta"], run["meta"]["start"]
    at = m["extra"][key] - t0
    rq, dur = run["requests"], max(r["t_send"] + r["e2e"] for r in run["requests"]) + 2
    pods = {}
    first = run["samples"][0]["models"][m["model"]][0]
    for e in run["events"]:
        if e["from"] == e["to"]:
            continue
        pods.setdefault(e["replica"], [(0.0, e["from"])] if e["from"] != "Cold" else []).append((epoch(e) - t0, e["to"]))
    assert pods, first
    pods = dict(sorted(pods.items(), key=lambda kv: kv[1][0][0]))  # oldest pod first
    x0, x1 = 150, W - 40
    X = lambda v: x0 + (x1 - x0) * v / dur
    lo, hi = math.log10(.02), math.log10(100)
    Y = lambda v: 450 - 170 * (math.log10(min(max(v, .02), 100)) - lo) / (hi - lo)

    def frame(t):
        f = Frame()
        header(f, title, f"Recorded test, {speed} times faster. Each dot is one request; higher means a longer wait for the first token")
        f.text(W - 32, 22, f"{t:.0f} s", 21, bold=True, anchor="ra")
        for i, (pod, ev) in enumerate(pods.items()):
            y = 100 + i * 44
            f.text(32, y + 5, f"Pod {i + 1}", 14, bold=True)
            for (u, st), nx in zip(ev, ev[1:] + [(dur, "")]):
                if st == "Cold" or t < u:
                    continue
                c = STATE[tier_of(st)]
                f.box(X(u), y, X(min(t, nx[0])), y + 28, mix(c, BG, .5) if st in MOVING else c, 4)
                if X(min(t, nx[0])) - X(u) > 70:
                    f.text(X(u) + 8, y + 6, st.upper(), 12, INK if st in MOVING else "#ffffff", True)
        for v, n in ((.1, "0.1 s"), (1, "1 s"), (10, "10 s")):
            f.line(x0, Y(v), x1, Y(v))
            f.text(x0 - 8, Y(v), n, 11, INK2, anchor="rm")
        ok = bad = held = 0
        for r in rq:
            x = X(r["t_send"])
            if r["ok"] and r["t_send"] + r["ttft"] <= t:
                ok += r["t_send"] + r["e2e"] <= t
                f.dot(x, Y(r["ttft"]), 4, "#eb6834" if r.get("retries") else POLICY["tiered"])
            elif not r["ok"] and r["t_send"] + r["e2e"] <= t:
                bad += 1
                f.line(x - 4, 262, x + 4, 270, FAIL, 2)
                f.line(x - 4, 270, x + 4, 262, FAIL, 2)
            elif r["t_send"] <= t:
                held += r["ok"]
                f.dot(x, Y(t - r["t_send"]), 4, "#c4c3be")
        if t >= at:
            f.line(X(at), 88, X(at), 455, INK, 1.5)
            f.text(X(at) + 6, 200 if len(pods) > 1 else 160, mark, 13, bold=True)
        for i, (n, v, c) in enumerate((("answered", ok, INK), ("waiting", held, INK2), ("failed", bad, FAIL if bad else INK2))):
            f.text(150 + i * 170, 478, v, 26, c, True)
            f.text(150 + i * 170 + 58, 488, n, 14, INK2)
        if any(r.get("retries") for r in rq):
            f.dot(W - 250, 495, 4, "#eb6834", False)
            f.text(W - 238, 486, "sent again to the new pod", 13, INK2)
        return f.done()
    n = int(dur / speed * fps)
    write(name, (frame(i * dur / n) for i in range(1, n + 1)), fps, 3)


def pod_kill():
    # The run with the most failed requests is shown.
    worst = max(a.runs("podkill/*"), key=lambda r: sum(not x["ok"] for x in r["requests"]))
    incident("pod_kill", os.path.relpath(worst["path"], a.RUNS), "killed_at", "The model's only pod is killed under traffic", "pod killed")


def rolling_update():
    incident("rolling_update", "rollout/rep1", "patched_at", "A new model version is rolled out under traffic", "new version")


ALL = [cluster_replay, request_journey, policy_race, coldstart_race, pod_kill, rolling_update]
if __name__ == "__main__":
    for g in ALL:
        if len(sys.argv) < 2 or g.__name__ in sys.argv[1:]:
            g()
