"""Sends a schedule of requests and records what the user would see."""
import asyncio
import json
import time

import aiohttp

URL = "http://127.0.0.1:30080/v1/chat/completions"


async def one(session, req, t0, timeout=240):
    """One streaming request. Times are seconds relative to the start of the run."""
    rec = {"id": req.id, "model": req.model, "t_sched": req.t, "max_tokens": req.max_tokens}
    body = {"model": req.model, "messages": [{"role": "user", "content": req.prompt}], "max_tokens": req.max_tokens,
            "stream": True, "temperature": 0, "ignore_eos": True, "stream_options": {"include_usage": True}}
    start = time.monotonic()
    rec["t_send"] = round(start - t0, 4)
    first = None
    try:
        async with session.post(URL, json=body, timeout=aiohttp.ClientTimeout(total=timeout)) as r:
            rec["status"] = r.status
            h = r.headers
            rec.update(tier=h.get("X-KH-Tier"), replica=h.get("X-KH-Replica"), wake_id=h.get("X-KH-Wake-Id"),
                       retries=int(h.get("X-KH-Retries", 0)))
            for k in ("Queue", "Room", "Wake"):
                if v := h.get(f"X-KH-{k}-Ms"):
                    rec[f"{k.lower()}_ms"] = float(v)
            if r.status != 200:
                rec["error"] = (await r.text())[:200]
            else:
                done = False
                async for line in r.content:
                    if not line.startswith(b"data:"):
                        continue
                    data = line[5:].strip()
                    if data == b"[DONE]":
                        done = True
                        break
                    msg = json.loads(data)
                    if "error" in msg:
                        raise RuntimeError(str(msg["error"])[:200])
                    if msg.get("usage"):
                        rec["tokens"] = msg["usage"]["completion_tokens"]
                        rec["prompt_tokens"] = msg["usage"]["prompt_tokens"]
                    if first is None and msg.get("choices"):
                        d = msg["choices"][0].get("delta", {})
                        if d.get("content") or d.get("reasoning") or d.get("reasoning_content"):
                            first = time.monotonic()
                if not done:
                    raise RuntimeError("stream ended early")
    except (aiohttp.ClientError, asyncio.TimeoutError, RuntimeError, ValueError, OSError) as e:
        rec["error"] = f"{type(e).__name__}: {e}"[:200]
    end = time.monotonic()
    rec["ok"] = "error" not in rec
    rec["ttft"] = round(first - start, 4) if first and rec["ok"] else None
    rec["e2e"] = round(end - start, 4)
    return rec


async def replay(reqs, on_start=None):
    """Open-loop replay: requests leave on schedule even if earlier ones are still waiting."""
    async with aiohttp.ClientSession(connector=aiohttp.TCPConnector(limit=0)) as s:
        t0 = time.monotonic() + 0.5
        wall0 = time.time() + 0.5
        side = asyncio.create_task(on_start(t0)) if on_start else None

        async def later(r):
            await asyncio.sleep(max(0, t0 + r.t - time.monotonic()))
            return await one(s, r, t0)

        recs = await asyncio.gather(*(later(r) for r in reqs))
        extra = await side if side else None
    # If Windows suspended the VM, wall clock and monotonic clock drift apart.
    drift = abs((time.time() - wall0) - (time.monotonic() - t0))
    return recs, wall0, time.time(), drift, extra
