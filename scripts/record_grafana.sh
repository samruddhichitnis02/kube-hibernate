#!/usr/bin/env bash
# Records the Grafana dashboard during a real run of the switching workload.
# This run is separate from the experiments, because the browser needs RAM and CPU.
set -euo pipefail
cd "$(dirname "$0")/.."
export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
[ -s docs/gifs/grafana.gif ] && { echo "already recorded"; exit 0; }
PY=/opt/khvenv/bin/python
$PY -m pip install -q "playwright==1.*"
$PY -m playwright install --with-deps chromium-headless-shell >/dev/null
kubectl -n kube-hibernate port-forward svc/grafana 3000:3000 >/dev/null &
trap 'kill %1' EXIT
cd bench && $PY -u record_grafana.py
