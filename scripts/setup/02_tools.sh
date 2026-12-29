#!/usr/bin/env bash
# Go toolchain and the k3s binary (not started here).
set -euo pipefail
. "$(dirname "$0")/versions.env"
if ! /usr/local/go/bin/go version 2>/dev/null | grep -q "go$GO_VERSION "; then
  curl -fsSL "https://go.dev/dl/go$GO_VERSION.linux-amd64.tar.gz" -o /root/go.tgz
  rm -rf /usr/local/go; tar -C /usr/local -xzf /root/go.tgz; rm /root/go.tgz
fi
echo 'export PATH=$PATH:/usr/local/go/bin:/root/go/bin' > /etc/profile.d/go.sh
if ! k3s --version 2>/dev/null | grep -qF "$K3S_VERSION"; then
  B="https://github.com/k3s-io/k3s/releases/download/${K3S_VERSION/+/%2B}"
  curl -fsSL "$B/k3s" -o /root/k3s
  curl -fsSL "$B/sha256sum-amd64.txt" | grep ' k3s$' | sed 's# k3s$# /root/k3s#' | sha256sum -c -
  install -m755 /root/k3s /usr/local/bin/k3s; rm /root/k3s
fi
/usr/local/go/bin/go version; k3s --version | head -1
