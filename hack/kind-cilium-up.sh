#!/usr/bin/env bash
# A disposable kind cluster whose network is Cilium: no default CNI, Cilium installed from its chart. Used by
# hack/e2e-cilium-apiserver-egress.sh, in CI and on a test machine. The current kubeconfig context becomes the new cluster.
#   KIND_NAME        cluster name (default cilium-e2e)
#   NODE_IMAGE       kind node image (default: the one the other end-to-end job uses)
#   CILIUM_VERSION   chart version of cilium/cilium
set -euo pipefail
KIND_NAME="${KIND_NAME:-cilium-e2e}"
NODE_IMAGE="${NODE_IMAGE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}"
CILIUM_VERSION="${CILIUM_VERSION:?set CILIUM_VERSION to the cilium/cilium chart version}"

kind create cluster --name "$KIND_NAME" --image "$NODE_IMAGE" --config - <<'YAML'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  disableDefaultCNI: true
YAML
helm repo add cilium https://helm.cilium.io >/dev/null
helm repo update cilium >/dev/null
helm upgrade --install cilium cilium/cilium --version "$CILIUM_VERSION" -n kube-system \
  --set ipam.mode=kubernetes --set operator.replicas=1 --set image.pullPolicy=IfNotPresent \
  --wait --timeout 10m
kubectl -n kube-system rollout status daemonset/cilium --timeout=5m
kubectl wait --for=condition=Ready node --all --timeout=5m
