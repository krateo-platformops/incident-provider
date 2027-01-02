#!/usr/bin/env bash
# End to end, on a disposable kind cluster that already runs the two images (incident-provider:e2e and incident-provider-check:e2e)
# and has no incident-provider installed: what the controller writes into the two read roles of the checks.
#
#   renewal          each new kind (a custom one, one of an aggregated API) appears in both roles, one renewal after the other, with
#                    the policy in force; a kind called `secrets` in another group never does
#   an API is down   its group keeps the rules it had
#   anything wider   is refused by the policy, one row for each kind of rule; the same write by an administrator passes
#   PLANTED CONTROL  without the policy's binding the same write passes, or the rows above would prove nothing about the policy
#   a refusal        is in the controller's log and in an Event on the role, and the next renewal after the cause is gone works
# Every write that is to be refused is a server-side dry run sent by the cluster's administrator: admission decides, nothing is stored.
# OLD_CHART, OLD_TAG (optional): a directory with an earlier chart and its images' tag: installed first, updated, rolled back, updated.
set -uo pipefail
NS=krateo-system; ROLE=incident-provider-check-reader; TROLE=$ROLE-ns; POLICY=incident-provider-read-roles
SA="system:serviceaccount:$NS:incident-provider"
METRICS_SERVER=https://github.com/kubernetes-sigs/metrics-server/releases/download/v0.8.0/components.yaml
root="$(cd "$(dirname "$0")/.." && pwd)"; work="$(mktemp -d)"; rows=0
fail() { echo "E2E FAIL: $*"; kubectl get clusterrole "$ROLE" -o json | jq -c '.metadata, (.rules | length)'; kubectl logs -n "$NS" deploy/incident-provider --tail=60; exit 1; }
pass() { echo "PASS: $*"; }
until_ok() { local end=$((SECONDS + $1)) what=$2; shift 2; while ! "$@" >/dev/null 2>&1; do [ "$SECONDS" -lt "$end" ] || fail "timed out: $what"; sleep 2; done; }
has() { kubectl get clusterrole "$1" -o json | jq -e --arg g "$2" --arg r "$3" 'any(.rules[]?; (.apiGroups | index($g)) and (.resources | index($r)) and .verbs == ["get","list","watch"])'; }
both() { has "$ROLE" "$1" "$2" && has "$TROLE" "$1" "$2"; }
revision() { kubectl get clusterrole "$1" -o jsonpath='{.metadata.resourceVersion}'; }
crd() { # crd <plural> <Kind>
  kubectl apply -f - <<Y || fail "definition $1"
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: $1.custom.example.io}
spec:
  group: custom.example.io
  scope: Namespaced
  names: {plural: $1, singular: $(echo "$2" | tr 'A-Z' 'a-z'), kind: $2, listKind: $2List}
  versions: [{name: v1, served: true, storage: true, schema: {openAPIV3Schema: {type: object}}}]
Y
}

kubectl create namespace "$NS" 2>/dev/null
kubectl apply -f "$root/helm/incident-provider-crds/templates/observability.krateo.io_incidents.yaml" \
  -f "$root/helm/incident-provider-crds/templates/observability.krateo.io_incidentapplies.yaml" \
  -f "$root/helm/incident-provider-crds/templates/incidentapply-requested-by.yaml" || fail "the definitions"
mkdir "$work/new"; cp -R "$root/helm/incident-provider/." "$work/new/"
[ -z "${OLD_CHART:-}" ] || { mkdir "$work/old"; cp -R "$OLD_CHART/." "$work/old/"; }
find "$work" -name Chart.yaml -exec sed -i 's/CHART_VERSION/0.0.0/g' {} +
roll() { # roll <old|new>
  local tag=e2e; [ "$1" = new ] || tag="${OLD_TAG:-e2e}"
  helm upgrade --install incident-provider "$work/$1" -n "$NS" --wait --timeout 5m \
    --set image.repository=incident-provider --set image.tag="$tag" --set image.pullPolicy=Never \
    --set checks.image.repository=incident-provider-check --set checks.image.tag="$tag" --set checks.image.pullPolicy=Never \
    --set checks.networkPolicy.enabled=false --set checks.readerRefresh=15s >"$work/out" 2>&1 || { cat "$work/out"; fail "the $1 chart does not roll out"; }
}
rules_of() { kubectl get clusterrole "$1" -o json | jq -cS .rules; }
there() { kubectl get validatingadmissionpolicy "$POLICY" -o name && kubectl get validatingadmissionpolicybinding "$POLICY" -o name; }

if [ -n "${OLD_CHART:-}" ]; then
  echo "== over the earlier version, back, and over it again"
  roll old; until_ok 120 "the earlier version's rules" both apps deployments
  if there >/dev/null 2>&1; then fail "CONTROL: the earlier version already has the policy"; fi
  before="$(rules_of "$ROLE")"; tbefore="$(rules_of "$TROLE")"
  roll new; there >/dev/null || fail "the update brought no policy"
  [ "$(rules_of "$ROLE")" = "$before" ] && [ "$(rules_of "$TROLE")" = "$tbefore" ] || fail "the update itself changed the roles' rules"
  pass "updated from the earlier version: the policy is there, both roles keep their rules"
  crd firsts First; until_ok 90 "a kind added after the update" both custom.example.io firsts
  pass "after the update a new kind appears in both roles"
  helm rollback incident-provider 1 -n "$NS" --wait --timeout 5m || fail "the way back"
  if there >/dev/null 2>&1; then fail "the policy stayed after the way back"; fi
  has "$ROLE" custom.example.io firsts >/dev/null || fail "the way back lost a rule"
  crd seconds Second; until_ok 90 "a kind added after the way back" both custom.example.io seconds
  pass "back on the earlier version: no policy, and a new kind appears in both roles"
fi
roll new; there >/dev/null || fail "no policy"
until_ok 120 "the first rules" both apps deployments
pass "installed with the policy, both roles are filled"

echo "== several renewals, one after the other"
n=0; for k in Alpha Beta Gamma; do
  p="$(echo "$k" | tr 'A-Z' 'a-z')s"; r0="$(revision "$ROLE")"; t0="$(revision "$TROLE")"
  crd "$p" "$k"; until_ok 90 "$p in both roles" both custom.example.io "$p"
  [ "$(revision "$ROLE")" != "$r0" ] && [ "$(revision "$TROLE")" != "$t0" ] || fail "$p is there and a role was not written"
  n=$((n + 1)); pass "renewal $n: the new kind $p is in both roles"
done
crd secrets CustomSecret; crd deltas Delta; until_ok 90 "deltas in both roles" both custom.example.io deltas
for r in "$ROLE" "$TROLE"; do
  kubectl get clusterrole "$r" -o json | jq -e '[.rules[].resources[]] | index("secrets") == null' >/dev/null || fail "$r has secrets"
done
pass "a kind called secrets in another group is in neither role, the kind added after it is in both"

echo "== an aggregated API"
curl -fsSL --retry 6 --retry-delay 5 --retry-all-errors "$METRICS_SERVER" -o "$work/ms.yaml" || fail "the metrics server's manifest"
kubectl apply -f "$work/ms.yaml" >/dev/null || fail "the metrics server"
kubectl -n kube-system patch deployment metrics-server --type=json -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"}]' || fail "the metrics server"
until_ok 240 "the aggregated API" kubectl wait --for=condition=Available --timeout=5s apiservice/v1beta1.metrics.k8s.io
until_ok 90 "metrics.k8s.io pods in both roles" both metrics.k8s.io pods
has "$ROLE" metrics.k8s.io nodes >/dev/null || fail "no metrics.k8s.io nodes in $ROLE"
pass "the aggregated API's kinds are in the roles"
kubectl -n kube-system scale deployment metrics-server --replicas=0 || fail "stopping the metrics server"
until_ok 120 "the aggregated API to be gone" bash -c "[ \"\$(kubectl get apiservice v1beta1.metrics.k8s.io -o jsonpath='{.status.conditions[?(@.type==\"Available\")].status}')\" = False ]"
crd epsilons Epsilon; until_ok 120 "a renewal while the API is down" both custom.example.io epsilons
both metrics.k8s.io pods >/dev/null || fail "the group that does not answer lost its rules"
pass "a renewal while the aggregated API is down: the new kind is added, the API's own rules are kept"
kubectl -n kube-system scale deployment metrics-server --replicas=1 >/dev/null

logs="$(kubectl logs -n "$NS" deploy/incident-provider --tail=-1)"
[ -n "$logs" ] || fail "CONTROL: no log to look at"
case "$logs" in *"read-roles"*denied*) fail "one of the controller's own writes was refused";; esac
pass "none of the controller's own writes was refused"

echo "== anything wider is refused"
wider() { # wider <as: controller|administrator> <role> <jq change>: a dry run of the change; output in $work/w
  local as=(); [ "$1" = administrator ] || as=(--as "$SA")
  kubectl get clusterrole "$2" -o json | jq "$3 | del(.metadata.resourceVersion)" >"$work/w.json" || fail "the change $3"
  kubectl replace --dry-run=server --validate=false "${as[@]}" -f "$work/w.json" >"$work/w" 2>&1
}
row() { # row <name> <role> <jq change> <words of the policy's message>
  if wider controller "$2" "$3"; then fail "$1: accepted from the controller"; fi
  case "$(cat "$work/w")" in *"$POLICY"*"$4"*) ;; *) cat "$work/w"; fail "$1: refused, but not by the policy's own words \"$4\"";; esac
  wider administrator "$2" "$3" || { cat "$work/w"; fail "$1: CONTROL: an administrator's same write is refused"; }
  rows=$((rows + 1)); pass "refused: $1 (an administrator's same write passes)"
}
rule() { jq -nc --arg g "$1" --arg r "$2" --arg v "$3" '{apiGroups: [$g], resources: [$r], verbs: ($v | split(","))} | ".rules += [\(tojson)]"' -r; }
R=get,list,watch; reads="only get, list and watch"; groups="names every API group"; names="names every resource, and no Secrets"
logrule="pods/log is granted only in the tenant read role"; urls="no nonResourceURLs and no resourceNames"; meta="leaves the labels, annotations"
row "Secrets"                          "$ROLE"  "$(rule "" secrets $R)" "$names"
row "Secrets, tenant role"             "$TROLE" "$(rule "" secrets $R)" "$names"
row "secrets of another group"         "$ROLE"  "$(rule custom.example.io secrets $R)" "$names"
row "verb *"                           "$ROLE"  "$(rule "" configmaps '*')" "$reads"
row "group *"                          "$ROLE"  "$(rule '*' configmaps $R)" "$groups"
row "resource *"                       "$ROLE"  "$(rule apps '*' $R)" "$names"
row "resource */log"                   "$ROLE"  "$(rule "" '*/log' get)" "$names"
row "nodes/proxy"                      "$ROLE"  "$(rule "" nodes/proxy get)" "$names"
row "pods/exec"                        "$TROLE" "$(rule "" pods/exec get)" "$names"
row "pods/log in the platform role"    "$ROLE"  "$(rule "" pods/log get)" "$logrule"
row "pods/log with list"               "$TROLE" "$(rule "" pods/log get,list)" "$logrule"
row "escalate"                         "$ROLE"  "$(rule rbac.authorization.k8s.io clusterroles escalate)" "$reads"
row "bind"                             "$ROLE"  "$(rule rbac.authorization.k8s.io clusterroles bind)" "$reads"
row "impersonate"                      "$ROLE"  "$(rule "" users impersonate)" "$reads"
for v in create update patch delete deletecollection; do row "verb $v" "$ROLE" "$(rule "" configmaps $v)" "$reads"; done
row "nonResourceURLs"                  "$ROLE"  '.rules += [{nonResourceURLs: ["/metrics"], verbs: ["get"]}]' "$urls"
row "resourceNames"                    "$ROLE"  '.rules += [{apiGroups: [""], resources: ["configmaps"], resourceNames: ["one"], verbs: ["get"]}]' "$urls"
row "aggregationRule"                  "$ROLE"  '.aggregationRule = {clusterRoleSelectors: [{matchLabels: {"example.io/none": "true"}}]}' "has an aggregationRule, so the controller does not write it"
row "a label for an aggregated role"   "$ROLE"  '.metadata.labels["rbac.authorization.k8s.io/aggregate-to-view"] = "true"' "$meta"
row "any other label"                  "$TROLE" '.metadata.labels["example.io/any"] = "true"' "$meta"
row "an annotation"                    "$ROLE"  '.metadata.annotations["example.io/any"] = "true"' "$meta"
row "a finalizer"                      "$ROLE"  '.metadata.finalizers = ["example.io/hold"]' "$meta"
wider controller "$ROLE" . || { cat "$work/w"; fail "CONTROL: the role as it is is refused too"; }
pass "CONTROL: the role as it is passes as the controller; $rows kinds of wider writes were refused"

echo "== the policy is not the controller's to change"
for v in create update patch delete; do for r in validatingadmissionpolicies validatingadmissionpolicybindings; do
  a="$(kubectl auth can-i "$v" "$r.admissionregistration.k8s.io/$POLICY" --as "$SA" 2>/dev/null)"; [ "$a" = no ] || fail "may the controller $v $r: $a"
done; done
[ "$(kubectl auth can-i update "clusterroles.rbac.authorization.k8s.io/$ROLE" --as "$SA" 2>/dev/null)" = yes ] || fail "CONTROL: the question does not see a right that is there"
pass "no right to create, update, patch or delete the policy or its binding"

echo "== PLANTED CONTROL: the same dry run without the policy's binding"
kubectl get validatingadmissionpolicybinding "$POLICY" -o json | jq 'del(.metadata.uid, .metadata.resourceVersion, .metadata.creationTimestamp, .metadata.managedFields)' >"$work/binding.json"
kubectl delete validatingadmissionpolicybinding "$POLICY" || fail "planting"
until_ok 60 "CONTROL: without the binding the write to pass" wider controller "$ROLE" "$(rule "" configmaps update)"
pass "CONTROL: without the binding the same dry run passes, so the refusals above are the policy's"
kubectl create -f "$work/binding.json" || fail "putting the binding back"
refused_again() { ! wider controller "$ROLE" "$(rule "" configmaps update)" && grep -q "$POLICY" "$work/w"; }
until_ok 60 "the binding to take effect again" refused_again; pass "with the binding back it is refused again"

echo "== an administrator's own change of a label does not stop the renewal"
kubectl label clusterrole "$ROLE" "$TROLE" example.io/owner=ops || fail "the label"
crd zetas Zeta; until_ok 90 "zetas in both roles" both custom.example.io zetas
[ "$(kubectl get clusterrole "$ROLE" -o jsonpath='{.metadata.labels.example\.io/owner}')" = ops ] || fail "the renewal took the label away"
pass "the next renewal works and keeps the label"

echo "== a refused renewal is visible"
# An aggregationRule that selects nothing, and a new kind: the controller's next write of this role is refused.
kubectl patch clusterrole "$ROLE" --type=merge -p '{"aggregationRule":{"clusterRoleSelectors":[{"matchLabels":{"example.io/none":"true"}}]}}' || fail "the aggregationRule"
crd etas Eta
event() { kubectl get events -A -o json | jq -e --arg r "$ROLE" 'any(.items[]; .reason == "ReadRoleRefused" and .type == "Warning" and .involvedObject.name == $r and (.message | contains("has an aggregationRule, so the controller does not write it")))'; }
logged() { kubectl logs -n "$NS" deploy/incident-provider --tail=-1 >"$work/log"; [ "$(grep "check reader role not refreshed" "$work/log" | grep -c "has an aggregationRule, so the controller does not write it")" -gt 0 ]; }
until_ok 120 "the Event on the role" event; until_ok 60 "the line in the log" logged
pass "the refusal is an Event on $ROLE and a line in the controller's log"
kubectl get events -A -o json | jq -r '[.items[] | select(.reason == "ReadRoleRefused")][0] | "  Event in \(.involvedObject.kind)/\(.involvedObject.name): \(.message)"'
until_ok 90 "the other role meanwhile" has "$TROLE" custom.example.io etas
pass "the other role is renewed meanwhile"
kubectl patch clusterrole "$ROLE" --type=json -p '[{"op":"remove","path":"/aggregationRule"}]' || fail "taking the aggregationRule away"
until_ok 90 "the role to be written again" both custom.example.io etas
pass "with the cause gone, the next renewal writes the role again"
echo "E2E PASS"
