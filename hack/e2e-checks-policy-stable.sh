#!/usr/bin/env bash
# On a real cluster (the current kubeconfig context, a disposable one): the chart's check network rules, applied again and again
# with the same values, never change. The API server drops what it does not keep (an empty list, null) and fills in defaults, so a
# template that renders such a field differs from the stored object on every comparison, and the release is upgraded again on every
# reconcile (the object's generation and the Helm revision rise without any change).
#   hack/e2e-checks-policy-stable.sh <mode>...      modes: port address cilium (cilium needs a Cilium cluster)
#   PLANT=1                                         renders `egress: []` again: the test must FAIL, or it proves nothing
set -uo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
NS=krateo-incident-checks
cp -R "$root/helm/incident-provider" "$tmp/chart"; sed -i.bak 's/CHART_VERSION/0.0.0/g' "$tmp/chart/Chart.yaml"
if [ "${PLANT:-}" = 1 ]; then
  python3 - "$tmp/chart/templates/checks.yaml" <<'PY'
import sys,re
p=sys.argv[1]; s=open(p).read()
n=re.sub(r"(\{\{- else if not \$apiServer \}\}\n)(.*?)(  \{\{- else \}\})", r"\1  egress: []\n\3", s, count=1, flags=re.S)
assert n!=s; open(p,'w').write(n)
PY
fi
fail() { echo "FAIL: $*"; exit 1; }
rc=0
for mode in "$@"; do
  args=(--set checks.networkPolicy.apiServerEgress="$mode")
  case "$mode" in
    port|cilium) args+=(--set 'checks.networkPolicy.apiServerPorts={6443}') ;;
  esac
  [ "$mode" = address ] && args=()
  # the policies only, as the release renders them (lookup works on a real cluster with --dry-run=server)
  render() { helm template incident-provider "$tmp/chart" -n krateo-system --dry-run=server -s templates/checks.yaml "${args[@]}"; }
  helm uninstall incident-provider -n krateo-system >/dev/null 2>&1; kubectl delete ns "$NS" --wait >/dev/null 2>&1
  kubectl create ns krateo-system >/dev/null 2>&1
  up() { helm upgrade --install incident-provider "$tmp/chart" -n krateo-system --no-hooks "${args[@]}" >"$tmp/up.log" 2>&1 || { cat "$tmp/up.log"; fail "$mode: helm upgrade failed"; }; }
  up
  g0="$(kubectl -n "$NS" get networkpolicy incident-provider-checks -o jsonpath='{.metadata.generation}')"
  bad=0
  for i in 1 2 3 4; do
    up
    render > "$tmp/m.yaml" || fail "$mode: render failed"
    kubectl diff --server-side --force-conflicts -f "$tmp/m.yaml" >"$tmp/diff.$i" 2>&1; d=$?
    [ "$d" = 0 ] || { bad=1; echo "  round $i: diff exit $d"; grep -E '^[-+] ' "$tmp/diff.$i" | head -8; }
  done
  g1="$(kubectl -n "$NS" get networkpolicy incident-provider-checks -o jsonpath='{.metadata.generation}')"
  if [ "$g0" = "$g1" ] && [ "$bad" = 0 ]; then echo "PASS: $mode: generation $g0 -> $g1 after 4 helm upgrades, and the live object equals the rendered one"
  else echo "FAIL: $mode: generation $g0 -> $g1, diff differences: $bad"; rc=1; fi
done
exit $rc
