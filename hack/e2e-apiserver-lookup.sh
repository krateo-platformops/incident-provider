#!/usr/bin/env bash
# On a real cluster (the current kubeconfig context, a disposable one): the check NetworkPolicy that the chart renders with its
# defaults names the apiserver's Service address and every endpoint address of it, found by the slices' label. The unit tests fake
# the cluster; this proves that a real apiserver's slice carries the label and that the list lookup answers.
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
cp -R "$root/helm/incident-provider" "$tmp/chart"; sed -i.bak 's/CHART_VERSION/0.0.0/g' "$tmp/chart/Chart.yaml"
render() { helm template incident-provider "$tmp/chart" -n krateo-system --dry-run=server -s templates/checks.yaml "$@"; }
want="$(kubectl -n default get svc kubernetes -o json | jq -r '.spec.clusterIPs[]')
$(kubectl -n default get endpointslices -l kubernetes.io/service-name=kubernetes -o json | jq -r '.items[].endpoints[].addresses[]')"
[ "$(wc -w <<<"$want")" -ge 2 ] || { echo "FAIL: the cluster lists no Service address or no endpoint of the apiserver"; exit 1; }
out="$(render)"
for ip in $want; do
  grep -qE "cidr: \"?${ip}/(32|128)" <<<"$out" || { echo "FAIL: $ip is not in the rendered policy"; exit 1; }
  echo "PASS: the policy names $ip"
done
out="$(render --set checks.networkPolicy.apiServerEgress=external)"
if grep -q 'cidr:' <<<"$out"; then echo "FAIL: external mode names an address"; exit 1; fi
if grep -q 'egress:' <<<"$out"; then echo "FAIL: external mode renders an egress key (an empty list is dropped when saved)"; exit 1; fi
echo "PASS: external mode allows no egress of its own"
