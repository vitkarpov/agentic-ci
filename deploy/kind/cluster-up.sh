#!/usr/bin/env bash
# The kind cluster and a local registry next to it, see
# https://kind.sigs.k8s.io/docs/user/local-registry/. Idempotent: run it again
# and it only fixes what's missing.
#
# The same image name works on both sides:
#   host:  docker push localhost:5001/agentic-ci-worker  -> 127.0.0.1:5001
#   nodes: containerd pulls localhost:5001/...           -> http://agentic-ci-registry:5000
#          (localhost in a node is the node itself, so hosts.toml redirects it
#          to the registry container over the kind docker network)
set -euo pipefail

CLUSTER=${KIND_CLUSTER:-agentic-ci}
REGISTRY=${REGISTRY_NAME:-agentic-ci-registry}
# Not 5000: AirPlay Receiver listens there on macOS.
REGISTRY_PORT=${REGISTRY_PORT:-5001}
CONFIG=$(dirname "$0")/cluster.yaml

for cmd in docker kind kubectl; do
	command -v "$cmd" >/dev/null || { echo "cluster-up: $cmd not found" >&2; exit 1; }
done

# 1. Registry. Bound to 127.0.0.1: pushes need no auth, so not on the LAN.
if [ "$(docker inspect -f '{{.State.Running}}' "$REGISTRY" 2>/dev/null)" != true ]; then
	docker rm -f "$REGISTRY" >/dev/null 2>&1 || true
	docker run -d --restart=always --name "$REGISTRY" \
		-p "127.0.0.1:${REGISTRY_PORT}:5000" registry:2 >/dev/null
	echo "registry $REGISTRY on localhost:$REGISTRY_PORT"
fi

# 2. Cluster.
if ! kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
	kind create cluster --name "$CLUSTER" --config "$CONFIG" --wait 120s
fi
nodes=$(kind get nodes --name "$CLUSTER")
for node in $nodes; do
	if ! docker exec "$node" grep -q 'config_path = "/etc/containerd/certs.d"' /etc/containerd/config.toml; then
		echo "cluster-up: $CLUSTER was created without the registry config ($node);" \
			"recreate it: make cluster-down cluster-up" >&2
		exit 1
	fi
done

# 3. Nodes resolve localhost:PORT to the registry container.
for node in $nodes; do
	dir="/etc/containerd/certs.d/localhost:${REGISTRY_PORT}"
	docker exec "$node" mkdir -p "$dir"
	printf '[host."http://%s:5000"]\n' "$REGISTRY" | docker exec -i "$node" cp /dev/stdin "$dir/hosts.toml"
done

# 4. The registry on the kind network, so nodes reach it by name.
if [ "$(docker inspect -f '{{json .NetworkSettings.Networks.kind}}' "$REGISTRY")" = null ]; then
	docker network connect kind "$REGISTRY"
fi

# 5. Tell tools which registry this cluster uses (KEP-1755).
kubectl --context "kind-$CLUSTER" apply -f - >/dev/null <<EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: local-registry-hosting
  namespace: kube-public
data:
  localRegistryHosting.v1: |
    host: "localhost:${REGISTRY_PORT}"
    help: "https://kind.sigs.k8s.io/docs/user/local-registry/"
EOF

kubectl config use-context "kind-$CLUSTER" >/dev/null
echo "cluster $CLUSTER ready, context kind-$CLUSTER, registry localhost:$REGISTRY_PORT"
