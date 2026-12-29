"""One visual style for all charts and animations."""
import glob

import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt
from matplotlib import font_manager

STATE = {"COLD": "#2a78d6", "WARM": "#eda100", "HOT": "#e34948"}
MOVING = {"Starting": "COLD", "Stopping": "COLD", "Waking": "WARM", "Sleeping": "WARM"}
POLICY = {"always-on": "#7d7c78", "scale-to-zero": "#00b894", "swap": "#8f3d14", "tiered": "#6a4ce2"}
POLICY_NAME = {"always-on": "Always-on", "scale-to-zero": "Scale-to-zero", "swap": "Swap, no sleep", "tiered": "HOT/WARM/COLD"}
MODEL_NAME = {"qwen2.5-0.5b": "Qwen2.5 0.5B", "qwen3-0.6b": "Qwen3 0.6B", "qwen2.5-coder-0.5b": "Qwen2.5 Coder 0.5B", "smollm2-360m": "SmolLM2 360M"}
# Cold-start phases: one hue per group, so weight loading stands out.
PHASE = {"scheduling": "#c9c8c3", "container_start": "#a5a49e", "process_init": "#7d7c78", "weight_loading": "#f47230",
         "engine_init": "#257de0", "server_ready": "#8fbdf0", "first_token": "#008a17"}
PHASE_NAME = {"scheduling": "Pod scheduling", "container_start": "Container start", "process_init": "Python and engine process start", "weight_loading": "Weight loading",
              "engine_init": "Engine init, compile, CUDA graphs", "server_ready": "Server ready", "first_token": "First token"}
INK, INK2, GRID, BG = "#191919", "#5f5e5a", "#e7e6e2", "#ffffff"

for f in glob.glob("/usr/share/fonts/**/Inter*.*tf", recursive=True):
    font_manager.fontManager.addfont(f)
FAMILY = "Inter" if any(f.name == "Inter" for f in font_manager.fontManager.ttflist) else "DejaVu Sans"
plt.rcParams.update({
    "font.family": [FAMILY, "DejaVu Sans"], "font.size": 11, "text.color": INK, "axes.labelcolor": INK2, "xtick.color": INK2, "ytick.color": INK2,
    "axes.edgecolor": GRID, "axes.spines.top": False, "axes.spines.right": False, "axes.grid": True, "grid.color": GRID, "grid.linewidth": 0.8,
    "axes.axisbelow": True, "axes.titlesize": 14, "axes.titleweight": "semibold", "axes.titlelocation": "left", "axes.titlepad": 14,
    "legend.frameon": False, "figure.facecolor": BG, "savefig.facecolor": BG, "savefig.dpi": 160, "xtick.major.size": 0, "ytick.major.size": 0,
})


def secs(v):
    """Short, readable duration."""
    if v is None:
        return "–"
    return f"{v * 1000:.0f} ms" if v < 1 else f"{v:.1f} s" if v < 100 else f"{v:.0f} s"


def tier_of(state):
    return MOVING.get(state, state.upper())
