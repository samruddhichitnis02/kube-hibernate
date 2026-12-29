#!/usr/bin/env bash
# Runs a repo script as root inside the project distro, from Git Bash or from the distro itself.
#   scripts/wsl.sh scripts/setup/01_base.sh [args]
if command -v wsl.exe >/dev/null && [ -z "${WSL_DISTRO_NAME:-}" ]; then
  MSYS_NO_PATHCONV=1 exec wsl.exe -d kube-hibernate -u root --cd "$(cd "$(dirname "$0")/.." && pwd -W)" -- bash "$@"
fi
exec bash "$@"
