#!/usr/bin/env bash
# On a real cluster (the current kubeconfig context, a disposable one): the chart's policies, written to the API server again and
# again with the same content, keep their generation. The server compares the old and the new spec on every write; an empty list in
# what is written (`egress: []`, `matchConditions: []`) is not equal to a missing one, so the generation rises, although the server
# drops the empty list when it stores the object and nothing changes. A controller that writes the object on every reconcile then
# raises the generation without end.
#   hack/e2e-checks-policy-stable.sh <mode>...   modes: port address cilium (cilium needs a Cilium cluster)
#   PLANT=1                                      renders the empty lists again: the test must FAIL, or it proves nothing
set -uo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
NS=krateo-incident-checks
cp -R "$root/helm/incident-provider" "$tmp/chart"; sed -i.bak 's/CHART_VERSION/0.0.0/g' "$tmp/chart/Chart.yaml"
if [ "${PLANT:-}" = 1 ]; then
  python3 - "$tmp/chart/templates" <<'PY'
import sys,re
d=sys.argv[1]
p=d+"/checks.yaml"; s=open(p).read()
n=re.sub(r"(\{\{- else if not \$apiServer \}\}\n)(.*?)(  \{\{- else \}\})", r"\1  egress: []\n\3", s, count=1, flags=re.S)
assert n!=s; open(p,'w').write(n)
p=d+"/closedreason.yaml"; s=open(p).read()
n=re.sub(r"  \{\{- /\* no `matchConditions.*?\*/\}\}\n", "  matchConditions: []\n", s, count=1)
assert n!=s; open(p,'w').write(n)
PY
fi
fail() { echo "FAIL: $*"; exit 1; }
gen() { kubectl get "$@" -o jsonpath='{.metadata.generation}'; }
rc=0
for mode in "$@"; do
  args=(--set checks.networkPolicy.apiServerEgress="$mode" --set 'closedReason.writers={system:serviceaccount:obs:writer}')
  case "$mode" in
    port|cilium) args+=(--set 'checks.networkPolicy.apiServerPorts={6443}') ;;
  esac
  [ "$mode" = address ] && args=(--set 'closedReason.writers={system:serviceaccount:obs:writer}')
  # the policies of the release as it renders them (lookup works with --dry-run=server), written directly, as a controller would
  render() { { helm template incident-provider "$tmp/chart" -n krateo-system --dry-run=server -s templates/checks.yaml -s templates/closedreason.yaml "${args[@]}" ||
      return 1; } | python3 -c 'import sys,yaml;print(yaml.safe_dump_all([x for x in yaml.safe_load_all(sys.stdin) if x and x["kind"] in ("Namespace","NetworkPolicy","CiliumNetworkPolicy","ValidatingAdmissionPolicy","ValidatingAdmissionPolicyBinding")]))'; }
  kubectl delete networkpolicy,ciliumnetworkpolicy --all -n "$NS" >/dev/null 2>&1
  kubectl delete validatingadmissionpolicybinding,validatingadmissionpolicy -l app.kubernetes.io/name=incident-provider >/dev/null 2>&1
  render > "$tmp/m.yaml" || fail "$mode: render failed"
  kubectl apply --server-side --force-conflicts -f "$tmp/m.yaml" >/dev/null || fail "$mode: apply failed"
  np0="$(gen -n "$NS" networkpolicy incident-provider-checks)"
  vap="$(kubectl get validatingadmissionpolicy -l app.kubernetes.io/name=incident-provider -o name | head -1)"
  [ -n "$vap" ] || fail "$mode: the closed-reason policy was not created"
  vp0="$(gen "$vap")"
  for i in 1 2 3 4; do
    kubectl apply --server-side --force-conflicts -f "$tmp/m.yaml" >/dev/null || fail "$mode: re-apply $i failed"
  done
  np1="$(gen -n "$NS" networkpolicy incident-provider-checks)"; vp1="$(gen "$vap")"
  if [ "$np0" = "$np1" ] && [ "$vp0" = "$vp1" ]; then
    echo "PASS: $mode: generation of the checks policy $np0 -> $np1 and of the closed-reason policy $vp0 -> $vp1 after 4 more direct writes"
  else
    echo "FAIL: $mode: generation of the checks policy $np0 -> $np1, of the closed-reason policy $vp0 -> $vp1 after 4 more direct writes"; rc=1
  fi
done
exit $rc
