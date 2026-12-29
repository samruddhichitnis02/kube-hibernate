#!/usr/bin/env bash
# System packages and the NVIDIA container toolkit. Run as root in the project distro.
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get -o DPkg::Lock::Timeout=120 update -qq
apt-get -o DPkg::Lock::Timeout=120 install -y -qq curl ca-certificates gnupg git make jq ffmpeg python3-venv rsync zstd gcc libc6-dev fonts-inter >/dev/null
K=/usr/share/keyrings/nvidia-container-toolkit-keyring.gpg
[ -s $K ] || curl -fsSL https://nvidia.github.io/libnvidia-container/gpgkey | gpg --batch --yes --dearmor -o $K
curl -fsSL https://nvidia.github.io/libnvidia-container/stable/deb/nvidia-container-toolkit.list \
  | sed "s#deb https://#deb [signed-by=$K] https://#" > /etc/apt/sources.list.d/nvidia-container-toolkit.list
apt-get -o DPkg::Lock::Timeout=120 update -qq
apt-get -o DPkg::Lock::Timeout=120 install -y -qq nvidia-container-toolkit >/dev/null
nvidia-ctk --version; ffmpeg -version | head -1
