"""Small helpers around kubectl, the operator's internal API and nvidia-smi."""
import json
import os
import subprocess
import threading
import time
import urllib.request

import yaml

NS = "kube-hibernate"
NAMES = {"qwen2.5-0.5b": "qwen25", "qwen3-0.6b": "qwen3", "qwen2.5-coder-0.5b": "coder", "smollm2-360m": "smollm"}
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
os.environ.setdefault("KUBECONFIG", "/etc/rancher/k3s/k3s.yaml")


def kubectl(*args, stdin=None, check=True):
    r = subprocess.run(["kubectl", "-n", NS, *args], input=stdin, text=True, capture_output=True)
    if check and r.returncode:
        raise RuntimeError(f"kubectl {' '.join(args)}: {r.stderr.strip()}")
    return r.stdout


_op = None


def api(path):
    """GET on the operator's internal API. Works because this runs on the node itself."""
    global _op
    for attempt in range(20):
        try:
            _op = _op or kubectl("get", "svc", "operator", "-o", "jsonpath={.spec.clusterIP}").strip()
            with urllib.request.urlopen(f"http://{_op}:9090{path}", timeout=5) as r:
                return json.load(r)
        except OSError:
            time.sleep(0.5)
    raise RuntimeError("operator API is not reachable")


def last_seq():
    ev = api("/internal/events?after=0")
    return ev[-1]["seq"] if ev else 0


def state():
    return {s["model"]: s for s in api("/internal/state") or []}


def wait_for(what, f, timeout=300, every=0.3):
    end = time.time() + timeout
    while time.time() < end:
        if v := f():
            return v
        time.sleep(every)
    raise TimeoutError(what)


def set_policy(**kv):
    base = yaml.safe_load(open(f"{ROOT}/deploy/app/10-policy.yaml"))["data"]
    data = {**base, **{k: str(v) for k, v in kv.items()}}
    # Replace, do not merge: keys of an earlier experiment must not survive.
    cm = {"apiVersion": "v1", "kind": "ConfigMap", "metadata": {"name": "tiering-policy", "namespace": NS}, "data": data}
    kubectl("apply", "-f", "-", stdin=json.dumps(cm))
    time.sleep(1)
    return data


def models_yaml():
    return list(yaml.safe_load_all(open(f"{ROOT}/deploy/app/50-models.yaml")))


def reset(spec_patch=None, only=None):
    """Delete all models, wait until every pod is gone, then create them again. All start COLD."""
    kubectl("delete", "modeldeployments", "--all", "--wait=true")
    wait_for("pods gone", lambda: not kubectl("get", "pods", "-l", "kubehibernate.io/managed=true", "-o", "name").strip() and not state())
    for md in models_yaml():
        if only and md["spec"]["modelName"] not in only:
            continue
        md["spec"].update(spec_patch or {})
        kubectl("apply", "-f", "-", stdin=json.dumps(md))
    n = len(only) if only else 4
    wait_for("models known", lambda: len(state()) == n)


class Sampler(threading.Thread):
    """Samples measured GPU memory and the operator's view about twice per second."""

    def __init__(self):
        super().__init__(daemon=True)
        self.rows, self.stop_flag = [], False

    def run(self):
        smi = subprocess.Popen(["nvidia-smi", "--query-gpu=memory.used,utilization.gpu,power.draw", "--format=csv,noheader,nounits", "-lms", "500"],
                               stdout=subprocess.PIPE, text=True)
        for line in smi.stdout:
            if self.stop_flag:
                break
            try:
                mem, util, power = (float(x) for x in line.split(","))
                st = state()
            except (ValueError, RuntimeError):
                continue
            self.rows.append({"t": time.time(), "gpu_mib": mem, "util": util, "power": power,
                              "models": {m: [s["state"], s["gpuMiB"], s["ramMiB"], s["waiting"], s["inFlight"]] for m, s in st.items()}})
        smi.kill()

    def finish(self):
        self.stop_flag = True
        self.join(timeout=5)
        return self.rows
