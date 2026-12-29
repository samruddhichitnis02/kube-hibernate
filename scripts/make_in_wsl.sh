#!/usr/bin/env bash
# Runs a make target inside the project distribution with the right PATH.
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$PATH:/usr/local/go/bin:/root/go/bin" KUBECONFIG=/etc/rancher/k3s/k3s.yaml
command -v make >/dev/null || { apt-get update -qq; apt-get install -y -qq make; }
exec make "$@"
