#!/usr/bin/env bash
# Installs Kata Containers with Cloud Hypervisor on every node of a kind cluster
# and creates the RuntimeClass "kata-clh-runtime-rs". The host must offer /dev/kvm.
#
# Usage: install.sh CLUSTER VERSION, where VERSION is a release such as 4.5.0.
set -euo pipefail

cluster=$1
version=$2
kind=${KIND:-kind}
helm=${HELM:-helm}
shim=clh-runtime-rs

for node in $("$kind" get nodes --name "$cluster"); do
  # Kata creates cgroups through D-Bus, which the nodes of kind lack.
  docker exec -i "$node" bash -euo pipefail <<'NODE'
test -c /dev/kvm || { echo "the host does not offer /dev/kvm" >&2; exit 1; }
apt-get update -qq
DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends dbus >/dev/null
systemctl daemon-reload
systemctl start dbus.socket dbus.service
NODE
done

"$helm" upgrade --install kata-deploy oci://ghcr.io/kata-containers/kata-deploy-charts/kata-deploy \
  --version "$version" --namespace kube-system --wait --timeout 15m \
  --set shims.disableAll=true --set "shims.$shim.enabled=true" --set "defaultShim.amd64=$shim" \
  --set-json 'tolerations=[{"operator":"Exists"}]' >/dev/null

for node in $("$kind" get nodes --name "$cluster"); do
  # Guests start slowly with nested virtualization, and the tests need little memory.
  # The time service of the guests contacts public NTP servers, which the sidecar
  # would record as denied connections of the agents.
  docker exec -i "$node" tee "/opt/kata/share/defaults/kata-containers/runtime-rs/runtimes/$shim/config.d/50-e2e.toml" >/dev/null <<'TOML'
[hypervisor.clh]
default_memory = 512
kernel_params = "systemd.mask=chrony.service"

[agent.kata]
reconnect_timeout_ms = 60000
TOML
done

kubectl wait --for=condition=Ready nodes --all --timeout=120s
kubectl get runtimeclass "kata-$shim"
