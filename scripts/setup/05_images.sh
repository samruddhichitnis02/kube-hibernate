#!/usr/bin/env bash
# Pulls all container images in parallel, so pod start time never includes a download.
set -euo pipefail
. "$(dirname "$0")/versions.env"
pids=(); for i in $VLLM_IMAGE $PROMETHEUS_IMAGE $GRAFANA_IMAGE docker.io/library/busybox:1.37; do crictl pull "$i" & pids+=($!); done
for p in "${pids[@]}"; do wait "$p"; done
crictl images
