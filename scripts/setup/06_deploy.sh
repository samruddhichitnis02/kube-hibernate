#!/usr/bin/env bash
# Builds the three Go images, loads them into k3s and applies all manifests.
set -euo pipefail
cd "$(dirname "$0")/../.."
. /etc/profile.d/go.sh; . /etc/profile.d/k3s.sh
command -v ko >/dev/null || go install github.com/google/ko@v0.19.2
for c in operator router gpu-exporter; do
  KO_DOCKER_REPO=kh.local ko build --push=false --tarball "/tmp/$c.tar" --base-import-paths -t dev "./cmd/$c" >/dev/null
  k3s ctr -n k8s.io images import "/tmp/$c.tar" >/dev/null
  rm "/tmp/$c.tar"
done
kubectl apply -f deploy/crd
kubectl apply -f deploy/app/00-namespace.yaml
kubectl -n kube-hibernate create configmap grafana-dashboards --from-file=deploy/monitoring/dashboards --dry-run=client -o yaml | kubectl apply -f -
[ "${KEEP_POLICY:-0}" = 1 ] || kubectl apply -f deploy/app/10-policy.yaml
kubectl apply -f deploy/app/20-operator.yaml -f deploy/app/30-router.yaml -f deploy/app/40-network-policy.yaml -f deploy/monitoring
kubectl -n kube-hibernate rollout restart deploy/operator deploy/router deploy/gpu-exporter
for d in operator router gpu-exporter prometheus grafana; do kubectl -n kube-hibernate rollout status "deploy/$d" --timeout=120s; done
