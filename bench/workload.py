"""Seeded traffic. The same seed always gives exactly the same requests."""
import random
from dataclasses import asdict, dataclass

MODELS = ["qwen2.5-0.5b", "qwen3-0.6b", "qwen2.5-coder-0.5b", "smollm2-360m"]

# Share of traffic, mean burst length, mean gap between bursts (seconds).
PROFILE = {
    "qwen2.5-0.5b": dict(rate=0.80, on=60, off=8),
    "qwen3-0.6b": dict(rate=0.50, on=35, off=25),
    "qwen2.5-coder-0.5b": dict(rate=0.45, on=12, off=50),
    "smollm2-360m": dict(rate=0.35, on=8, off=80),
}
TOPICS = ["how a bicycle stays upright", "why the sky is blue", "how bread rises", "what a compiler does",
          "how vaccines work", "why leaves change colour", "how a suspension bridge carries load", "what inflation means",
          "how to sort a list of numbers", "how tides form", "why cats purr", "how a battery stores energy"]
STYLES = ["for a ten year old", "in a formal tone", "as a short story", "as a list of steps", "with one worked example"]


@dataclass
class Request:
    id: int
    t: float  # seconds after the start of the run
    model: str
    prompt: str
    max_tokens: int


def _prompt(rng: random.Random) -> str:
    notes = " ".join(f"Note {i + 1}: mention {rng.choice(TOPICS)}." for i in range(rng.randint(1, 12)))
    return f"Explain {rng.choice(TOPICS)} {rng.choice(STYLES)}. {notes}"


def _finish(rng, raw):
    raw.sort()
    return [Request(i, round(t, 3), m, _prompt(rng), rng.choice([16, 32, 48, 64, 96])) for i, (t, m) in enumerate(raw)]


def bursty(seed: int, duration: float) -> list[Request]:
    """Uneven popularity: each model alternates between bursts and silence."""
    rng, raw = random.Random(f"bursty-{seed}"), []
    for m, p in PROFILE.items():
        t = rng.uniform(0, p["off"])
        while t < duration:
            end = t + rng.expovariate(1 / p["on"])
            while t < min(end, duration):
                raw.append((t, m))
                t += rng.expovariate(p["rate"])
            t = max(t, end) + rng.expovariate(1 / p["off"])
    return _finish(rng, raw)


def switching(seed: int, duration: float) -> list[Request]:
    """Fast switching: every few seconds the traffic jumps to a different model."""
    rng, raw, t, last = random.Random(f"switching-{seed}"), [], 0.0, None
    while t < duration:
        last = rng.choice([m for m in MODELS if m != last])
        for _ in range(rng.randint(2, 4)):
            if t < duration:
                raw.append((t, last))
            t += rng.uniform(0.3, 1.2)
        t += rng.uniform(1, 5)
    return _finish(rng, raw)


WORKLOADS = {"bursty": (bursty, 300), "switching": (switching, 180)}


def build(name: str, seed: int, duration: float | None = None) -> list[Request]:
    fn, default = WORKLOADS[name]
    return fn(seed, duration or default)


def as_dicts(reqs):
    return [asdict(r) for r in reqs]
