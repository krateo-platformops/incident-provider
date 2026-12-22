#!/usr/bin/env bash
# End to end, on the kind cluster hack/e2e-tenant-confinement.sh used (the chart is installed, the two images
# are loaded): the closed-reason annotation can be written only by closedReason.writers, and the controller
# believes it only while the admission policy that says so is live.
#
#   writer                     closes with spec.closed and the annotation: resolution.by alert-recovered / analysis-failed
#   a person with edit rights  is refused to add, change or remove the annotation (on create, on update, through
#                              the status subresource); closing without it, or editing anything else, still works
#   PLANTED CONTROL            with the policy deleted the same refused writes succeed, so the refusals above are
#                              the policy's and not a quirk of the test; and the controller, finding no live
#                              policy, records the person's close as by user although the annotation says
#                              analysis-failed; put back, it believes the writer again
#   no writers                 no policy is installed, nothing is blocked: the writer's close is accepted, recorded by user
set -uo pipefail

PLATFORM_NS=krateo-system
NS=closed-reason-e2e
WRITER="system:serviceaccount:alert-provider-e2e:krateo-alert-provider"
KEY=observability.krateo.io/closed-reason
root="$(cd "$(dirname "$0")/.." && pwd)"

dump() {
  echo "::group::diagnostics"
  kubectl get incidents -A -o yaml || true
  kubectl get validatingadmissionpolicy,validatingadmissionpolicybinding || true
  kubectl logs -n "$PLATFORM_NS" deploy/incident-provider --tail=200 || true
  echo "::endgroup::"
}
fail() { echo "E2E FAIL: $*"; dump; exit 1; }
need() { "$@" || fail "command failed: $*"; }
until_ok() {
  local limit=$1 what=$2; shift 2
  local end=$((SECONDS + limit))
  while ! "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$end" ] || fail "timed out after ${limit}s waiting for: $what"
    sleep 3
  done
}

as_writer=(--as "$WRITER")
as_person=(--as person-with-edit-rights)

incident() { # incident <name> [annotation]
  cat <<YAML
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: $1
  namespace: $NS
  labels: {observability.krateo.io/analysis: human}
$( [ -z "${2:-}" ] || printf '  annotations:\n    %s: %s\n' "$KEY" "$2" )
spec:
  alertRef: {name: alert-$1, namespace: $NS}
YAML
}
create_as() { incident "$2" "${3:-}" | kubectl --as "$1" --field-manager "fm-$1" create -f -; }
by() { kubectl -n "$NS" get incident "$1" -o jsonpath='{.status.resolution.by}' 2>/dev/null; }
reason() { kubectl -n "$NS" get incident "$1" -o jsonpath="{.metadata.annotations.observability\.krateo\.io/closed-reason}" 2>/dev/null; }
wait_by() { # wait_by <incident> <by>
  local n=$1 want=$2 end=$((SECONDS + 90))
  while [ "$(by "$n")" != "$want" ]; do
    [ "$SECONDS" -lt "$end" ] || fail "$n: status.resolution.by is '$(by "$n")', want $want"
    sleep 3
  done
}
# refused <message> <command...>: the command must fail, naming the policy.
refused() {
  local what=$1; shift
  local out; out="$("$@" 2>&1)" && fail "$what: not refused"
  case "$out" in *closedReason.writers*) ;; *) fail "$what: refused, but not by the closed-reason policy: $out";; esac
  echo "PASS: $what is refused"
}
patch() { # patch <user args...> -- <incident> <json>
  local u=(); while [ "$1" != -- ]; do u+=("$1"); shift; done; shift
  kubectl "${u[@]}" --field-manager "fm-${u[1]}" -n "$NS" patch incident "$1" --type=merge -p "$2"
}

echo "== fixtures: a namespace, and edit rights on incidents for the writer and for a person"
need kubectl create namespace "$NS"
need kubectl create namespace alert-provider-e2e
need kubectl apply -f - <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: closed-reason-e2e-editor}
rules:
  - apiGroups: [observability.krateo.io]
    resources: [incidents, incidents/status]
    verbs: [get, list, create, update, patch]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: closed-reason-e2e-editor}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: closed-reason-e2e-editor}
subjects:
  - {kind: ServiceAccount, name: krateo-alert-provider, namespace: alert-provider-e2e}
  - {kind: User, apiGroup: rbac.authorization.k8s.io, name: person-with-edit-rights}
YAML

chart="$(mktemp -d)/incident-provider"
cp -R "$root/helm/incident-provider" "$chart"
sed -i 's/CHART_VERSION/0.0.0/g' "$chart/Chart.yaml"
upgrade() { # upgrade <helm args...>
  need helm upgrade --install incident-provider "$chart" -n "$PLATFORM_NS" --wait --timeout 5m --reuse-values "$@"
}

policy_enforced() { # a person's annotated create is refused (also: the policy has had time to take effect)
  ! incident probe-enforced "$1" | kubectl "${as_person[@]}" create -f - --dry-run=server >/dev/null 2>&1
}

echo "== writers set: the policy is live"
upgrade --set "closedReason.writers={$WRITER}"
until_ok 120 "the closed-reason policy to be enforced" policy_enforced alert-recovered

echo "== a person with edit rights"
need create_as person-with-edit-rights plain
echo "PASS: a person creates an incident without the annotation"
refused "a person creating an incident with the annotation" create_as person-with-edit-rights forged analysis-failed
refused "a person adding the annotation" patch "${as_person[@]}" -- plain "{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}}}"
refused "a person adding the annotation and closing in one patch" patch "${as_person[@]}" -- plain "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"
[ "$(reason plain)" = "" ] || fail "the annotation is on the incident the person was refused"
# Through the status subresource the apiserver ignores metadata, or the policy refuses it: either way it must not land.
patch "${as_person[@]}" --subresource=status -- plain "{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}}}" >/dev/null 2>&1
[ "$(reason plain)" = "" ] || fail "the annotation landed through the status subresource"
echo "PASS: no annotation through the status subresource"
need patch "${as_person[@]}" -- plain '{"metadata":{"labels":{"edited":"yes"}}}'
echo "PASS: a person edits other metadata"
need patch "${as_person[@]}" -- plain '{"spec":{"closed":true}}'
wait_by plain user
echo "PASS: a person closes without the annotation: resolution.by user"

echo "== the writer"
need create_as "$WRITER" recovered
need patch "${as_writer[@]}" -- recovered "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"
wait_by recovered alert-recovered
echo "PASS: the writer closes with alert-recovered: resolution.by alert-recovered (planted control: the annotation is believed)"
need create_as "$WRITER" failed
need patch "${as_writer[@]}" -- failed "{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}},\"spec\":{\"closed\":true}}"
wait_by failed analysis-failed
echo "PASS: the writer closes with analysis-failed: resolution.by analysis-failed"

echo "== a person against the writer's annotation"
need create_as "$WRITER" annotated
need patch "${as_writer[@]}" -- annotated "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}}}"
refused "a person changing the annotation" patch "${as_person[@]}" -- annotated "{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}}}"
refused "a person removing the annotation" patch "${as_person[@]}" -- annotated "{\"metadata\":{\"annotations\":{\"$KEY\":null}}}"
[ "$(reason annotated)" = "alert-recovered" ] || fail "the writer's annotation changed: $(reason annotated)"
need patch "${as_person[@]}" -- annotated '{"spec":{"closed":true}}'
wait_by annotated user
echo "PASS: a person closing an incident the writer annotated is by user, the annotation untouched"

echo "== PLANTED CONTROL: the policy deleted, the refused writes succeed, and the controller believes nothing"
need kubectl delete validatingadmissionpolicybinding incident-provider-closed-reason
open_now() { patch "${as_person[@]}" -- open1 "{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}}}"; }
need create_as person-with-edit-rights open1
until_ok 120 "the policy's removal to take effect (a person can write the annotation)" open_now
echo "PASS: planted control: without the policy the person writes the annotation, so the refusals above are the policy's"
need patch "${as_person[@]}" -- open1 '{"spec":{"closed":true}}'
wait_by open1 user
echo "PASS: no live policy: a close with the annotation analysis-failed in the same write is recorded as by user"
need kubectl delete validatingadmissionpolicy incident-provider-closed-reason
need create_as "$WRITER" open2
need patch "${as_writer[@]}" -- open2 "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"
wait_by open2 user
echo "PASS: no live policy: even the writer's close is by user"

echo "== put back by the chart: refused again, believed again"
upgrade --set "closedReason.writers={$WRITER}"
until_ok 120 "the policy to be enforced again" policy_enforced alert-recovered
need create_as "$WRITER" back
need patch "${as_writer[@]}" -- back "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"
wait_by back alert-recovered
echo "PASS: the chart put the policy back and the writer's close is believed again"

echo "== no writers: no policy, nothing blocked, the controller believes nothing"
upgrade --set 'closedReason.writers={}'
gone() { ! kubectl get validatingadmissionpolicy incident-provider-closed-reason >/dev/null 2>&1 && ! kubectl get validatingadmissionpolicybinding incident-provider-closed-reason >/dev/null 2>&1; }
until_ok 60 "the policy and binding to be removed" gone
echo "PASS: no writers: the chart installs no policy and no binding"
need create_as "$WRITER" none
none_close() { patch "${as_writer[@]}" -- none "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"; }
until_ok 120 "the writer's close to be accepted" none_close
wait_by none user
echo "PASS: no writers: the writer's close is accepted and recorded as by user"
echo "ALL PASS"
