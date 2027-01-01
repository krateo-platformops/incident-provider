#!/usr/bin/env bash
# On a Cilium cluster (the current kubeconfig context, a disposable one, hack/kind-cilium-up.sh): what the check
# CiliumNetworkPolicy of `checks.networkPolicy.apiServerEgress: cilium` lets a check pod reach.
#
# The entity kube-apiserver names a machine, not a port. A rule to it without toPorts opens every port of the apiserver's
# machine: the kubelet's 10250, etcd, SSH. The chart therefore renders toPorts with the apiserver's own port. Proved here:
#
#   CONTROL    no policy at all: the apiserver's port and 10250 of the same address both answer from a check pod, so the
#              probe works and the port tested is really open
#   PLANTED    the rule as it was (toEntities kube-apiserver, no toPorts): 10250 answers too. That is the fault; the test
#   FAULT      must see it, or the result below proves nothing
#   THE CHART  the policy the chart renders: the apiserver's port answers, 10250 of the same address does not
#   WRONG PORT a policy for another port closes the apiserver: the port in the values is what decides
set -uo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
NS=krateo-incident-checks
PROBE_IMAGE="${PROBE_IMAGE:-busybox:1.37.0}"

dump() {
  echo "::group::diagnostics"
  kubectl get networkpolicy,ciliumnetworkpolicy -A -o yaml || true
  kubectl -n kube-system get pods -o wide || true
  kubectl -n kube-system exec ds/cilium -- cilium-dbg endpoint list || true
  echo "::endgroup::"
}
fail() { echo "E2E FAIL: $*"; dump; exit 1; }
need() { "$@" || fail "command failed: $*"; }

# The apiserver, the way Cilium sees it: the address and port its endpoints name.
ip="$(kubectl -n default get endpointslices -l kubernetes.io/service-name=kubernetes -o jsonpath='{.items[0].endpoints[0].addresses[0]}')"
port="$(kubectl -n default get endpointslices -l kubernetes.io/service-name=kubernetes -o jsonpath='{.items[0].ports[0].port}')"
[ -n "$ip" ] && [ -n "$port" ] || fail "the cluster names no apiserver address or port"
echo "== the apiserver is $ip:$port; the kubelet of the same machine is $ip:10250"
[ "$port" != 10250 ] || fail "the apiserver listens on 10250: this test cannot tell the two apart"

need kubectl create namespace "$NS"
need kubectl create namespace krateo-system # the release namespace: the chart puts the right to read pod logs there
need kubectl -n "$NS" run probe --image="$PROBE_IMAGE" --labels=app.kubernetes.io/component=incident-check \
  --restart=Never --command -- sleep 3600
need kubectl -n "$NS" wait --for=condition=Ready pod/probe --timeout=180s

reach() { # reach <port>: the check pod opens a TCP connection to the apiserver's address on that port
  kubectl -n "$NS" exec probe -- sh -c "nc -w 3 $ip $1 </dev/null >/dev/null 2>&1"
}
until_state() { # until_state <open|closed> <port> <what>: wait until the connection answers (open) or is dropped (closed), 120 s
  local want=$1 p=$2 what=$3 end=$((SECONDS + 120))
  while true; do
    if reach "$p"; then got=open; else got=closed; fi
    [ "$got" = "$want" ] && return 0
    [ "$SECONDS" -lt "$end" ] || fail "$what: port $p is $got, want $want"
    sleep 3
  done
}
steady() { # steady <open|closed> <port> <what>: it stays so for 10 s (a policy that is still being applied must not pass)
  local want=$1 p=$2 what=$3 end=$((SECONDS + 10))
  while [ "$SECONDS" -lt "$end" ]; do
    if reach "$p"; then got=open; else got=closed; fi
    [ "$got" = "$want" ] || fail "$what: port $p was $got during the check, want $want"
    sleep 2
  done
}

echo "== CONTROL: no policy, both ports answer"
until_state open "$port" "no policy"
until_state open 10250 "no policy"
echo "PASS: control: with no policy the apiserver's port $port and the kubelet's 10250 both answer, so the probe works"

echo "== PLANTED FAULT: the rule without toPorts (the chart's old output)"
need kubectl apply -f - <<YAML
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: incident-provider-checks, namespace: $NS}
spec:
  podSelector: {matchLabels: {app.kubernetes.io/component: incident-check}}
  policyTypes: [Ingress, Egress]
  egress: []
---
apiVersion: cilium.io/v2
kind: CiliumNetworkPolicy
metadata: {name: incident-provider-checks-apiserver, namespace: $NS}
spec:
  endpointSelector: {matchLabels: {app.kubernetes.io/component: incident-check}}
  egress:
    - toEntities: [kube-apiserver]
YAML
until_state open "$port" "rule without toPorts"
until_state open 10250 "rule without toPorts"
echo "PASS: planted fault: a rule to kube-apiserver without toPorts leaves the kubelet's 10250 open, the apiserver's $port answers; this is what the test must catch"
need kubectl -n "$NS" delete ciliumnetworkpolicy incident-provider-checks-apiserver
need kubectl -n "$NS" delete networkpolicy incident-provider-checks
until_state open 10250 "policies removed"

echo "== THE CHART: what it renders with apiServerEgress cilium and the apiserver's own port"
chart="$(mktemp -d)/incident-provider"
cp -R "$root/helm/incident-provider" "$chart"
sed -i.bak 's/CHART_VERSION/0.0.0/g' "$chart/Chart.yaml"
rendered="$(helm template incident-provider "$chart" -n krateo-system -s templates/checks.yaml \
  --set checks.createNamespace=false --set checks.networkPolicy.apiServerEgress=cilium \
  --set "checks.networkPolicy.apiServerPorts={$port}")" || fail "the chart does not render"
grep -q 'toPorts' <<<"$rendered" || fail "the rendered Cilium policy has no toPorts"
need kubectl apply -f - <<<"$rendered"
until_state closed 10250 "the chart's policy"
until_state open "$port" "the chart's policy"
steady closed 10250 "the chart's policy"
steady open "$port" "the chart's policy"
echo "PASS: with the chart's policy the apiserver's port $port answers and 10250 of the same address does not"

echo "== the port is the apiserver's own, not another: a policy for a different port closes the apiserver"
wrong=$((port + 1))
need kubectl apply -f - <<<"$(helm template incident-provider "$chart" -n krateo-system -s templates/checks.yaml \
  --set checks.createNamespace=false --set checks.networkPolicy.apiServerEgress=cilium \
  --set "checks.networkPolicy.apiServerPorts={$wrong}")"
until_state closed "$port" "a policy for port $wrong"
echo "PASS: with apiServerPorts $wrong the apiserver's $port is closed: the port in the values decides"
echo "ALL PASS"
