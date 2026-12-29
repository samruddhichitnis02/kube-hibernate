"""Generates the Grafana dashboard JSON, so colours and queries stay consistent."""
import json
import os

STATE = {"COLD": "#5B8DEF", "WARM": "#F5A524", "HOT": "#E5484D"}
OUT = os.path.join(os.path.dirname(__file__), "..", "deploy", "monitoring", "dashboards", "kube-hibernate.json")
panels, pid = [], 0


def panel(title, kind, x, y, w, h, targets, unit=None, desc="", **extra):
    global pid
    pid += 1
    fc = {"defaults": {"unit": unit or "short", **extra.pop("defaults", {})}, "overrides": extra.pop("overrides", [])}
    if kind == "timeseries":
        fc["defaults"].setdefault("custom", {"lineWidth": 2, "fillOpacity": 12, "showPoints": "never", **extra.pop("custom", {})})
    panels.append({"id": pid, "title": title, "description": desc, "type": kind, "datasource": {"type": "prometheus", "uid": "prom"},
                   "gridPos": {"x": x, "y": y, "w": w, "h": h}, "fieldConfig": fc,
                   "targets": [{"refId": chr(65 + i), "expr": e, "legendFormat": l, "instant": kind in ("stat", "bargauge")} for i, (e, l) in enumerate(targets)],
                   **extra})


def colour(name, c):
    return {"matcher": {"id": "byName", "options": name}, "properties": [{"id": "color", "value": {"mode": "fixed", "fixedColor": c}}]}


maps = [{"type": "value", "options": {str(i): {"text": t, "color": STATE[t], "index": i} for i, t in enumerate(("COLD", "WARM", "HOT"))}}]
single = {"options": {"colorMode": "value", "graphMode": "none", "reduceOptions": {"calcs": ["lastNotNull"]}}}

panel("Model state", "state-timeline", 0, 0, 16, 8, [("kh_model_tier", "{{model}}")], desc="Tier of every model over time.",
      defaults={"mappings": maps, "custom": {"fillOpacity": 85, "lineWidth": 0}}, options={"mergeValues": True, "showValue": "auto", "rowHeight": 0.85})
panel("Requests held", "stat", 16, 0, 4, 4, [("sum(kh_queue_length)", "")], **single)
panel("Failed requests", "stat", 20, 0, 4, 4, [('round(sum(increase(kh_router_requests_total{code!~"2..|499"}[$__range]))) or vector(0)', "")], **single)
panel("Warm wake-ups", "stat", 16, 4, 4, 4, [('round(sum(increase(kh_wakeups_total{tier="WARM"}[$__range]))) or vector(0)', "")], defaults={"color": {"mode": "fixed", "fixedColor": STATE["WARM"]}}, **single)
panel("Cold starts", "stat", 20, 4, 4, 4, [('round(sum(increase(kh_wakeups_total{tier="COLD"}[$__range]))) or vector(0)', "")], defaults={"color": {"mode": "fixed", "fixedColor": STATE["COLD"]}}, **single)
panel("GPU memory", "timeseries", 0, 8, 12, 8, [("kh_gpu_memory_used_mib", "measured"), ("sum(kh_gpu_reserved_mib)", "reserved by operator"), ('kh_budget_mib{kind="gpu"}', "budget")], "decmbytes",
      overrides=[colour("measured", "#30A46C"), colour("reserved by operator", "#8E8C99"), colour("budget", "#E5484D")])
panel("Requests waiting per model", "timeseries", 12, 8, 12, 8, [("kh_queue_length", "{{model}}")])
q = "histogram_quantile({}, sum by (le) (rate(kh_router_{}_seconds_bucket[1m])))"
panel("Time to first token", "timeseries", 0, 16, 8, 8, [(q.format(p, "ttft"), n) for p, n in ((.5, "P50"), (.95, "P95"), (.99, "P99"))], "s")
panel("End-to-end latency", "timeseries", 8, 16, 8, 8, [(q.format(p, "request"), n) for p, n in ((.5, "P50"), (.95, "P95"), (.99, "P99"))], "s")
panel("Throughput", "timeseries", 16, 16, 8, 8, [("sum by (model) (rate(kh_router_requests_total[30s]))", "{{model}}")], "reqps")
panel("Average wake time by tier", "timeseries", 0, 24, 8, 7, [("sum by (tier) (increase(kh_wake_seconds_sum[5m])) / sum by (tier) (increase(kh_wake_seconds_count[5m]))", "{{tier}}")], "s",
      overrides=[colour(t, STATE[t]) for t in ("WARM", "COLD")])
panel("Latest cold start, by phase", "bargauge", 8, 24, 8, 7, [("max by (phase) (kh_cold_phase_seconds)", "{{phase}}")], "s",
      options={"orientation": "horizontal", "displayMode": "basic", "reduceOptions": {"calcs": ["lastNotNull"]}})
panel("vLLM generated tokens per second", "timeseries", 16, 24, 8, 7, [("sum by (model_name) (rate(vllm:generation_tokens_total[30s]))", "{{model_name}}")])

json.dump({"uid": "kube-hibernate", "title": "kube-hibernate", "schemaVersion": 41, "version": 1, "refresh": "5s", "timezone": "browser",
           "time": {"from": "now-10m", "to": "now"}, "style": "dark", "panels": panels, "tags": ["kube-hibernate"]}, open(OUT, "w"), indent=1)
