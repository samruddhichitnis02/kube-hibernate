#!/usr/bin/env bash
# Downloads model weights to /models/<name>, all models in parallel. Resumable.
set -euo pipefail
. "$(dirname "$0")/versions.env"
get() { # repo
  local d=/models/$(basename "$1") f
  mkdir -p "$d"
  for f in $(curl -fsSL "https://huggingface.co/api/models/$1" | python3 -c "
import json,sys
for s in json.load(sys.stdin)['siblings']:
    n=s['rfilename']
    if '/' not in n and n.endswith(('.json','.safetensors','.txt','.jinja','.model')): print(n)"); do
    [ -e "$d/$f" ] || { curl -fsSL -C - --retry 5 "https://huggingface.co/$1/resolve/main/$f" -o "$d/$f.part" && mv "$d/$f.part" "$d/$f"; }
  done
  du -sh "$d"
}
pids=(); for m in $MODELS; do get "$m" & pids+=($!); done
for p in "${pids[@]}"; do wait "$p"; done
