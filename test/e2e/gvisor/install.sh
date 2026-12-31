#!/usr/bin/env bash
# Installs gVisor on every node of a kind cluster and creates the RuntimeClass
# "gvisor".
#
# Usage: install.sh CLUSTER VERSION, where VERSION is a release date such as
# 20261231.
set -euo pipefail

cluster=$1
version=$2
kind=${KIND:-kind}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
arch=$(uname -m)
url="https://storage.googleapis.com/gvisor/releases/release/$version/$arch"
curl --fail --silent --show-error --location --retry 5 --output-dir "$work" --remote-name-all \
  "$url/gvisor.tar.zstd" "$url/gvisor.tar.zstd.sha512"
(cd "$work" && sha512sum --check gvisor.tar.zstd.sha512)
zstd --quiet --decompress "$work/gvisor.tar.zstd" -o "$work/gvisor.tar"

for node in $("$kind" get nodes --name "$cluster"); do
  docker cp "$work/gvisor.tar" "$node:/root/gvisor.tar"
  docker exec -i "$node" bash -euo pipefail <<'NODE'
tar -xf /root/gvisor.tar -C /usr/local/bin
rm /root/gvisor.tar
# kap-init installs iptables rules, for which gVisor needs raw sockets.
cat > /etc/containerd/runsc.toml <<'TOML'
[runsc_config]
  net-raw = "true"
TOML
cat >> /etc/containerd/config.toml <<'TOML'

[plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runsc]
  runtime_type = "io.containerd.runsc.v1"
  [plugins."io.containerd.cri.v1.runtime".containerd.runtimes.runsc.options]
    TypeUrl = "io.containerd.runsc.v1.options"
    ConfigPath = "/etc/containerd/runsc.toml"
TOML
systemctl restart containerd
NODE
done

kubectl wait --for=condition=Ready nodes --all --timeout=120s
kubectl apply -f - <<'YAML'
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: gvisor
handler: runsc
YAML
