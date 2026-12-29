#!/usr/bin/env bash
# Starts k3s with the NVIDIA runtime and installs the device plugin with GPU time-slicing.
set -euo pipefail
cd "$(dirname "$0")/../.."
. scripts/setup/versions.env
CONFIG="/etc/systemd/system/kh-zram.service /etc/systemd/system/kh-clock.service /etc/systemd/system/k3s.service /var/lib/rancher/k3s/agent/etc/kubelet.conf.d/10-swap.conf"
before=$({ cat $CONFIG 2>/dev/null || true; } | sha256sum)
# Compressed swap in RAM. Idle Python memory of sleeping models shrinks a lot; no SSD writes.
cat > /etc/systemd/system/kh-zram.service <<'U'
[Unit]
Description=zram swap for kube-hibernate
Before=k3s.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'modprobe zram; grep -q zram0 /proc/swaps || { echo 12G > /sys/block/zram0/disksize && mkswap /dev/zram0 && swapon -p 100 /dev/zram0; }; sysctl -w vm.swappiness=180 vm.page-cluster=0'
[Install]
WantedBy=multi-user.target
U
# WSL's default clock source (tsc) drifted against Windows by over 1%, and time sync then moved the
# clock in steps. The Hyper-V clock matches Windows, so timings are right and no step is needed.
cat > /etc/systemd/system/kh-clock.service <<'U'
[Unit]
Description=accurate clock source for kube-hibernate
Before=k3s.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'c=/sys/devices/system/clocksource/clocksource0; ! grep -q hyperv_clocksource_tsc_page $c/available_clocksource || echo hyperv_clocksource_tsc_page > $c/current_clocksource'
[Install]
WantedBy=multi-user.target
U
# Pods may use swap in proportion to their memory request (the kubelet default is no swap).
mkdir -p /var/lib/rancher/k3s/agent/etc/kubelet.conf.d
cat > /var/lib/rancher/k3s/agent/etc/kubelet.conf.d/10-swap.conf <<'U'
apiVersion: kubelet.config.k8s.io/v1beta1
kind: KubeletConfiguration
memorySwap: {swapBehavior: LimitedSwap}
U
cat > /etc/systemd/system/k3s.service <<U
[Unit]
Description=k3s for kube-hibernate
After=network-online.target
[Service]
Type=notify
KillMode=process
Delegate=yes
LimitNOFILE=1048576
LimitMEMLOCK=infinity
TasksMax=infinity
Restart=always
RestartSec=5s
ExecStart=/usr/local/bin/k3s server --disable traefik,metrics-server,servicelb --default-runtime nvidia --write-kubeconfig-mode 600 --kubelet-arg=eviction-hard=nodefs.available<1%%,imagefs.available<1%%,memory.available<100Mi
[Install]
WantedBy=multi-user.target
U
ln -sf /usr/local/bin/k3s /usr/local/bin/kubectl
ln -sf /usr/local/bin/k3s /usr/local/bin/crictl
# Reload and restart only after a change. After a restart the kubelet reports 2.5 CPUs for every pod
# that kept running, and then nothing new can be scheduled. New pods get the right value.
restarted=0
if [ "$before" != "$(cat $CONFIG | sha256sum)" ] || ! systemctl is-active -q k3s; then
  systemctl daemon-reload
  systemctl enable -q --now kh-zram kh-clock
  systemctl disable -q --now systemd-timesyncd 2>/dev/null || true
  systemctl enable -q k3s
  systemctl restart k3s
  restarted=1
else
  echo "k3s is running and its settings did not change"
fi
echo 'export KUBECONFIG=/etc/rancher/k3s/k3s.yaml' > /etc/profile.d/k3s.sh
export KUBECONFIG=/etc/rancher/k3s/k3s.yaml
until kubectl get nodes 2>/dev/null | grep -q ' Ready'; do sleep 2; done
[ $restarted = 0 ] || kubectl delete pods -A --field-selector=status.phase=Running --wait=true
grep -n 'nvidia' /var/lib/rancher/k3s/agent/etc/containerd/config.toml | head
sed "s#__VERSION__#$DEVICE_PLUGIN_VERSION#" deploy/cluster/device-plugin.yaml | kubectl apply -f -
kubectl -n kube-system rollout status ds/nvidia-device-plugin --timeout=300s
for _ in $(seq 60); do
  n=$(kubectl get node -o jsonpath='{.items[0].status.allocatable.nvidia\.com/gpu}')
  [ "${n:-0}" != 0 ] && break; sleep 2
done
echo "allocatable nvidia.com/gpu: ${n:-0}"
[ "${n:-0}" != 0 ]
