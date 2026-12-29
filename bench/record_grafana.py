"""Takes a screenshot of the live dashboard every two seconds while real traffic runs, and makes a GIF."""
import asyncio
import io
import os

from PIL import Image
from playwright.async_api import async_playwright

import cluster as k
from client import replay
from gifs import write
from run import prime
from workload import build

URL = "http://127.0.0.1:3000/d/kube-hibernate?kiosk&theme=light&refresh=2s&from=now-4m&to=now"


async def record():
    shots = []
    async with async_playwright() as p:
        browser = await p.chromium.launch(args=["--disable-gpu"])
        page = await browser.new_page(viewport={"width": 1440, "height": 1010})
        await page.goto(URL)
        await page.wait_for_timeout(8000)

        async def side(_):
            for _ in range(95):
                shots.append(await page.screenshot())
                await page.wait_for_timeout(1500)
        await replay(build("switching", 9, 170), side)
        await page.set_viewport_size({"width": 1440, "height": 1300})
        await page.wait_for_timeout(4000)
        os.makedirs(f"{k.ROOT}/docs/screenshots", exist_ok=True)
        await page.screenshot(path=f"{k.ROOT}/docs/screenshots/grafana.png")
        await browser.close()
    return shots


def main():
    k.set_policy(mode="tiered")
    k.reset()
    prime("tiered")
    shots = asyncio.run(record())
    write("grafana", (Image.open(io.BytesIO(s)).convert("RGB").resize((960, 673), Image.LANCZOS) for s in shots), fps=8)


if __name__ == "__main__":
    main()
