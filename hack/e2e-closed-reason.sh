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
#   only with the close        the annotation can be set only in the request that turns spec.closed on (even the writer is
#                              refused on its own, after the close, and a person cannot reopen: the CRD refuses); a person closing with the
#                              writer's own field manager name is recorded as user; old objects that carry the annotation cannot
#                              be closed with it until a writer removes it
#   Critical                   even the writer is refused an alert-recovered close of an incident whose status.severity or
#                              severity label is Critical, unknown or missing; the same patch on a Medium one is accepted
#                              (PLANTED CONTROL), and analysis-failed on a Critical one is accepted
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

# LABEL_SEV and STATUS_SEV are the severity label and status.severity of the incidents made below: Medium, unless a case sets
# them (none: not set at all).
LABEL_SEV=Medium
STATUS_SEV=Medium
incident() { # incident <name> [annotation]
  cat <<YAML
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: $1
  namespace: $NS
  labels: {observability.krateo.io/analysis: human$( [ "$LABEL_SEV" = none ] || printf ', observability.krateo.io/severity: %s' "$LABEL_SEV" )}
$( [ -z "${2:-}" ] || printf '  annotations:\n    %s: %s\n' "$KEY" "$2" )
spec:
  alertRef: {name: alert-$1, namespace: $NS}
YAML
}
create_as() { # create_as <user> <name> [annotation]: the writer's incidents also get status.severity, as alert-provider writes it
  incident "$2" "${3:-}" | kubectl --as "$1" --field-manager "fm-$1" create -f - || return 1
  if [ "$1" = "$WRITER" ] && [ "$STATUS_SEV" != none ]; then
    kubectl --as "$1" -n "$NS" patch incident "$2" --subresource=status --type=merge -p "{\"status\":{\"severity\":\"$STATUS_SEV\"}}" >/dev/null || return 1
  fi
}
by() { kubectl -n "$NS" get incident "$1" -o jsonpath='{.status.resolution.by}' 2>/dev/null; }
reason() { kubectl -n "$NS" get incident "$1" -o jsonpath="{.metadata.annotations.observability\.krateo\.io/closed-reason}" 2>/dev/null; }
wait_by() { # wait_by <incident> <by> [seconds]
  local n=$1 want=$2 end=$((SECONDS + ${3:-90}))
  while [ "$(by "$n")" != "$want" ]; do
    [ "$SECONDS" -lt "$end" ] || fail "$n: status.resolution.by is '$(by "$n")', want $want"
    sleep 3
  done
}
# refused_severity <message> <command...>: the command must fail, naming the severity rule.
refused_severity() {
  local what=$1; shift
  local out; out="$("$@" 2>&1)" && fail "$what: not refused"
  case "$out" in *"never closed by alert-recovered"*) ;; *) fail "$what: refused, but not by the severity rule: $out";; esac
  echo "PASS: $what is refused"
}
# refused_with <text> <message> <command...>: the command must fail, and the policy's message must contain text.
refused_with() {
  local text=$1 what=$2; shift 2
  local out; out="$("$@" 2>&1)" && fail "$what: not refused"
  case "$out" in *"$text"*) ;; *) fail "$what: refused, but not with \"$text\": $out";; esac
  echo "PASS: $what is refused"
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
  # One field manager per user, as separate clients have: the controller tells the writer's close from a person's by who owns spec.closed
  # (kubectl's default manager name is the same for everybody).
  # FM overrides it: a person who uses the writer's own manager name (a client chooses its name).
  kubectl "${u[@]}" --field-manager "${FM:-fm-${u[1]}}" -n "$NS" patch incident "$1" --type=merge -p "$2"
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
# The first switch-on, not waited for: the controller that runs now was started with no writers (no fingerprints) while the
# policy is the chart's new one. A writer's close made as soon as the policy is enforced, whichever pod looks at it, must end
# as the writer's: held while the old pod looks, believed by the new one.
need helm upgrade --install incident-provider "$chart" -n "$PLATFORM_NS" --reuse-values --set "closedReason.writers={$WRITER}"
until_ok 120 "the closed-reason policy to be enforced" policy_enforced alert-recovered
need create_as "$WRITER" rollout
need patch "${as_writer[@]}" -- rollout "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"
need kubectl -n "$PLATFORM_NS" rollout status deploy/incident-provider --timeout=5m
wait_by rollout alert-recovered 420
echo "PASS: the first switch-on: a writer's close made while the controller is replaced is recorded as the writer's, not as user"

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

echo "== Critical, unknown or missing severity: not even the writer closes it as alert-recovered"
closed_recovered="{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"
closed_failed="{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}},\"spec\":{\"closed\":true}}"
LABEL_SEV=Critical STATUS_SEV=Critical; need create_as "$WRITER" crit
refused_severity "the writer closing a Critical incident as alert-recovered" patch "${as_writer[@]}" -- crit "$closed_recovered"
LABEL_SEV=Medium STATUS_SEV=Critical; need create_as "$WRITER" crit-status
refused_severity "the writer closing an incident whose status.severity is Critical (label Medium)" patch "${as_writer[@]}" -- crit-status "$closed_recovered"
LABEL_SEV=Critical STATUS_SEV=Medium; need create_as "$WRITER" crit-label
refused_severity "the writer closing an incident whose label is Critical (status.severity Medium)" patch "${as_writer[@]}" -- crit-label "$closed_recovered"
LABEL_SEV=Urgent STATUS_SEV=Medium; need create_as "$WRITER" unknown-label
refused_severity "the writer closing an incident with an unknown severity label" patch "${as_writer[@]}" -- unknown-label "$closed_recovered"
LABEL_SEV=none STATUS_SEV=none; need create_as "$WRITER" nosev
refused_severity "the writer closing an incident with no severity" patch "${as_writer[@]}" -- nosev "$closed_recovered"
LABEL_SEV=Medium STATUS_SEV=none; need create_as "$WRITER" nostatus
refused_severity "the writer closing an incident with no status.severity (label Medium)" patch "${as_writer[@]}" -- nostatus "$closed_recovered"
[ "$(reason crit)" = "" ] && [ "$(by crit)" = "" ] || fail "the refused close of the Critical incident landed (annotation '$(reason crit)', by '$(by crit)')"
need patch "${as_writer[@]}" -- crit "$closed_failed"
wait_by crit analysis-failed
echo "PASS: analysis-failed on a Critical incident is not refused (the rule is about alert-recovered only)"
LABEL_SEV=Low STATUS_SEV=High; need create_as "$WRITER" low-high
need patch "${as_writer[@]}" -- low-high "$closed_recovered"
wait_by low-high alert-recovered
echo "PASS: planted control: the same patch on an incident that is High and Low is accepted and believed"
LABEL_SEV=Medium STATUS_SEV=Medium

echo "== the annotation only with the close, and a field manager name is no identity"
only_ann="{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}}}"
need create_as "$WRITER" lone
refused_with "only in the request that closes the incident" "the writer setting the annotation on its own" patch "${as_writer[@]}" -- lone "$only_ann"
[ "$(reason lone)" = "" ] || fail "the writer's lone annotation landed: $(reason lone)"
need create_as "$WRITER" annotated
need patch "${as_writer[@]}" -- annotated "$closed_recovered"
wait_by annotated alert-recovered
echo "PASS: the writer closes with the annotation in one patch: alert-recovered"
refused_with "only in the request that closes the incident" "the writer changing the annotation after the close" patch "${as_writer[@]}" -- annotated "{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}}}"
refused "a person changing the annotation" patch "${as_person[@]}" -- annotated "{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}}}"
refused "a person removing the annotation" patch "${as_person[@]}" -- annotated "{\"metadata\":{\"annotations\":{\"$KEY\":null}}}"
refused_with "closed cannot be unset" "a person reopening an incident the writer closed" patch "${as_person[@]}" -- annotated '{"spec":{"closed":false}}'
[ "$(reason annotated)" = "alert-recovered" ] || fail "the writer's annotation changed: $(reason annotated)"
need create_as person-with-edit-rights trick
FM="fm-$WRITER" need patch "${as_person[@]}" -- trick '{"spec":{"closed":true}}'
wait_by trick user
echo "PASS: a person closing with the writer's own field manager name is recorded as user: the annotation never exists without the writer's close"

echo "== PLANTED CONTROL: the policy deleted, the refused writes succeed, and the controller believes nothing"
need kubectl delete validatingadmissionpolicybinding incident-provider-closed-reason
open_now() { patch "${as_person[@]}" -- open1 "{\"metadata\":{\"annotations\":{\"$KEY\":\"analysis-failed\"}}}"; }
need create_as person-with-edit-rights open1
until_ok 120 "the policy's removal to take effect (a person can write the annotation)" open_now
echo "PASS: planted control: without the policy the person writes the annotation, so the refusals above are the policy's"
need create_as "$WRITER" legacy
need patch "${as_writer[@]}" -- legacy "$only_ann"
[ "$(reason legacy)" = "alert-recovered" ] || fail "without the policy the writer's lone annotation did not land"
echo "PASS: planted control: without the policy the writer's lone annotation lands (the state the policy now makes impossible), so the refusal of it above is the policy's"
need patch "${as_person[@]}" -- open1 '{"spec":{"closed":true}}'
need kubectl delete validatingadmissionpolicy incident-provider-closed-reason
need create_as "$WRITER" open2
need patch "${as_writer[@]}" -- open2 "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"
# A policy or binding that is missing while the controller holds fingerprints can be the new pod up before the policy
# (closedReason.writers just set): the close is held for five minutes, plus up to a poll interval, and only then
# recorded as by user. Both incidents wait out the same window.
sleep 60
for n in open1 open2; do
  [ "$(by "$n")" = "" ] || fail "$n: recorded as '$(by "$n")' at once, want it held while the policy is missing"
done
echo "PASS: no live policy: the annotated closes are held, not recorded at once"
wait_by open1 user 480
echo "PASS: no live policy: a close with the annotation analysis-failed in the same write is recorded as by user, after the hold"
wait_by open2 user 60
echo "PASS: no live policy: even the writer's close is by user"

echo "== put back by the chart: refused again, believed again"
upgrade --set "closedReason.writers={$WRITER}"
until_ok 120 "the policy to be enforced again" policy_enforced alert-recovered
need create_as "$WRITER" back
need patch "${as_writer[@]}" -- back "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"
wait_by back alert-recovered
echo "PASS: the chart put the policy back and the writer's close is believed again"

echo "== an incident that carries the annotation from before (it cannot arise now; this covers old objects)"
as_person_with_writer_manager() { FM="fm-$WRITER" patch "${as_person[@]}" -- "$1" "$2"; }
refused_with "already carries the annotation" "a person closing it, with the writer's field manager name" as_person_with_writer_manager legacy '{"spec":{"closed":true}}'
refused_with "already carries the annotation" "the writer closing it without changing the annotation" patch "${as_writer[@]}" -- legacy '{"spec":{"closed":true}}'
[ "$(by legacy)" = "" ] || fail "the refused close of the old incident landed"
need patch "${as_writer[@]}" -- legacy "{\"metadata\":{\"annotations\":{\"$KEY\":null}}}"
echo "PASS: a writer removes the old annotation on its own"
need as_person_with_writer_manager legacy '{"spec":{"closed":true}}'
wait_by legacy user
echo "PASS: without the annotation a person's close, even with the writer's manager name, is by user"

echo "== no writers: no policy, nothing blocked, the controller believes nothing"
upgrade --set-json 'closedReason.writers=[]'  # --set 'writers={}' makes [""], which the schema refuses
gone() { ! kubectl get validatingadmissionpolicy incident-provider-closed-reason >/dev/null 2>&1 && ! kubectl get validatingadmissionpolicybinding incident-provider-closed-reason >/dev/null 2>&1; }
until_ok 60 "the policy and binding to be removed" gone
echo "PASS: no writers: the chart installs no policy and no binding"
need create_as "$WRITER" none
none_close() { patch "${as_writer[@]}" -- none "{\"metadata\":{\"annotations\":{\"$KEY\":\"alert-recovered\"}},\"spec\":{\"closed\":true}}"; }
until_ok 120 "the writer's close to be accepted" none_close
wait_by none user
echo "PASS: no writers: the writer's close is accepted and recorded as by user"
echo "ALL PASS"
