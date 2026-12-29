#!/usr/bin/env bash
# One command from Windows (Git Bash): creates the WSL2 distribution if needed and runs "make all" in it.
#   bash scripts/all.sh            everything
#   bash scripts/all.sh report     one make target
set -euo pipefail
cd "$(dirname "$0")/.."
if ! wsl.exe -l -q | tr -d '\0\r' | grep -qx kube-hibernate; then
  wsl.exe --install -d Ubuntu-24.04 --name kube-hibernate --no-launch
fi
stop="$(mktemp -u)"
powershell.exe -NoProfile -ExecutionPolicy Bypass -File scripts/keep_awake.ps1 -StopFile "$(cygpath -w "$stop")" &
trap 'touch "$stop"' EXIT
bash scripts/wsl.sh scripts/make_in_wsl.sh "${1:-all}"
