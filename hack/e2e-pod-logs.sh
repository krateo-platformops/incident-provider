#!/usr/bin/env bash
# End to end, on a kind cluster that already runs the two images (incident-provider:e2e and incident-provider-check:e2e) and has no
# incident-provider installed: a platform incident's checks read pods' logs only in the namespaces of checks.podLogNamespaces.
#
#   default                         the namespaces of checks.platformNamespaces; one of them does not exist: the install succeeds,
#                                   leaves it out and names it; created later, the next upgrade binds it
#   a check in a bound namespace    reads the log: its exit code is the verdict
#   a check in another namespace    unknown, with the sentence that names the reason, whatever the script made of the refusal
#   a namespace named but missing   the upgrade is refused before anything changes
#   a check that stopped            runs again by itself when the list changes: without the right it stops again, with it it gives its result
#   PLANTED CONTROL                 a cluster-wide right to read logs: the same check MUST then give a verdict, or this test cannot
#                                   tell a right that is missing from one that is there
# OLD_CHART (optional): a directory with an earlier chart, installed first with the same values, so that the first step is an update.
set -uo pipefail
NS=krateo-system; CHECKS_NS=krateo-incident-checks; PROBE=logs-other; LATE=logs-late; HOME_NS=logs-home
root="$(cd "$(dirname "$0")/.." && pwd)"; work="$(mktemp -d)"
fail() { echo "E2E FAIL: $*"; kubectl get incidents -n "$NS" -o yaml; kubectl logs -n "$NS" deploy/incident-provider --tail=100; exit 1; }
pass() { echo "PASS: $*"; }
until_ok() { local end=$((SECONDS + $1)) what=$2; shift 2; while ! "$@" >/dev/null 2>&1; do [ "$SECONDS" -lt "$end" ] || fail "timed out: $what"; sleep 3; done; }
sa="system:serviceaccount:$CHECKS_NS:incident-check"
may() { # may <namespace>: yes or no; anything else is an error, never an answer
  local o; o="$(kubectl create -o jsonpath='{.status.allowed}' -f - <<Y
apiVersion: authorization.k8s.io/v1
kind: SubjectAccessReview
spec: {user: "$sa", groups: ["system:serviceaccounts", "system:serviceaccounts:$CHECKS_NS", "system:authenticated"], resourceAttributes: {namespace: "$1", verb: get, resource: pods, subresource: log}}
Y
)" || { echo error; return; }
  case "$o" in true) echo yes;; false|"") echo no;; *) echo "error $o";; esac
}
# A binding takes a moment to reach the authorizer, so an answer that is not the wanted one is asked again for 20 s.
expect() { local g end=$((SECONDS + 20)); while g="$(may "$1")"; [ "$g" != "$2" ] && [ "$SECONDS" -lt "$end" ]; do sleep 1; done; [ "$g" = "$2" ] && pass "$3 ($1: $g)" || fail "$3 ($1: got $g, want $2)"; }

kubectl get namespace "$NS" >/dev/null 2>&1 || kubectl create namespace "$NS" || fail "namespace"
for n in "$HOME_NS" "$PROBE"; do
  kubectl create namespace "$n" || fail "namespace $n"
  kubectl -n "$n" run talker --image=incident-provider-check:e2e --image-pull-policy=Never --restart=Never --command -- bash -c 'echo e2e-line; sleep 3600' || fail "pod in $n"
done
for n in "$HOME_NS" "$PROBE"; do kubectl -n "$n" wait pod/talker --for=condition=Ready --timeout=120s || fail "pod in $n"; until_ok 60 "the line in $n's log" bash -c "kubectl -n $n logs talker | grep e2e-line"; done

kubectl apply -f "$root/helm/incident-provider-crds/templates/observability.krateo.io_incidents.yaml" \
  -f "$root/helm/incident-provider-crds/templates/observability.krateo.io_incidentapplies.yaml" \
  -f "$root/helm/incident-provider-crds/templates/incidentapply-requested-by.yaml" || fail "the definitions"
mkdir "$work/new"; cp -R "$root/helm/incident-provider/." "$work/new/"
[ -z "${OLD_CHART:-}" ] || { mkdir "$work/old"; cp -R "$OLD_CHART/." "$work/old/"; }
find "$work" -name Chart.yaml -exec sed -i 's/CHART_VERSION/0.0.0/g' {} +
roll() { # roll <chart> <more arguments>
  local c=$1; shift
  helm upgrade --install incident-provider "$work/$c" -n "$NS" --wait --timeout 5m \
    --set image.repository=incident-provider --set image.tag="${TAG:-e2e}" --set image.pullPolicy=Never \
    --set checks.image.repository=incident-provider-check --set checks.image.tag=e2e --set checks.image.pullPolicy=Never \
    --set checks.networkPolicy.enabled=false --set controller.leaderElection=false --set controller.pollInterval=5s \
    --set checks.readerRefresh=15s --set "checks.platformNamespaces={$NS,$HOME_NS,$LATE}" "$@"
}
if [ -n "${OLD_CHART:-}" ]; then
  TAG="${OLD_TAG:-e2e}" roll old || fail "the earlier version does not install"
  until_ok 120 "the earlier version's right to read logs" bash -c "kubectl get clusterrole incident-provider-check-reader -o yaml | grep pods/log || kubectl get clusterrolebinding incident-provider-check-view"
  expect "$PROBE" yes "CONTROL: the earlier version reads logs in every namespace"
fi
echo "== default: the platform namespaces, one of which does not exist"
roll new >"$work/out" 2>&1; rc=$?; cat "$work/out"; [ "$rc" = 0 ] || fail "a missing platform namespace broke the install or update"
grep -q "NOTE: $LATE (from checks.platformNamespaces) does not exist" "$work/out" || fail "the release notes do not name $LATE"
[ "$(kubectl get clusterrole incident-provider-check-logs -o jsonpath='{.metadata.annotations.observability\.krateo\.io/pod-log-namespaces-missing}')" = "$LATE" ] || fail "the role does not name $LATE"
pass "installed without $LATE, and it is named"
wide_gone() { [ "$(may "$PROBE")" = no ]; }
until_ok 120 "the controller to take the log right out of the cluster-wide role" wide_gone
until_ok 120 "the cluster-wide reads" bash -c "kubectl get clusterrole incident-provider-check-reader -o jsonpath='{.rules[*].resources[*]}' | grep -w configmaps"
expect "$NS" yes "logs in the release namespace"; expect "$HOME_NS" yes "logs in a platform namespace"; expect "$PROBE" no "no logs elsewhere"

incident() { # incident <name> <namespace whose log it reads>: exit 0 when the line is there, 1 when it is not
  kubectl apply -f - >/dev/null <<Y || fail "incident $1"
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata: {name: $1, namespace: $NS, labels: {observability.krateo.io/analysis: human}}
spec: {alertRef: {name: $1, namespace: $NS}}
Y
  kubectl -n "$NS" patch incident "$1" --subresource=status --type=merge \
    -p "$(jq -nc --arg s "! kubectl -n $2 logs talker | grep e2e-line >/dev/null" '{status:{state:"Open",howToFix:{precondition:$s}}}')" >/dev/null || fail "incident $1"
}
field() { kubectl -n "$NS" get incident "$1" -o jsonpath="{.status.lastChecks.precondition.$2}"; }
ran() { [ -n "$(field "$1" since)" ]; }
echo "== a check where it may read the log, and one where it may not"
incident here "$HOME_NS"; incident elsewhere "$PROBE"
until_ok 240 "the check in $HOME_NS" ran here; until_ok 240 "the check in $PROBE" ran elsewhere
[ "$(field here exit)" = 1 ] && [ -z "$(field here output)" ] || fail "the check that may read the log: exit $(field here exit), $(field here output)"
pass "where it may read the log, the script's own exit code 1 is the result"
[ "$(field elsewhere exit)" = 70 ] || fail "the check that may not read the log gave exit $(field elsewhere exit)"
case "$(field elsewhere output)" in "the script may not read pods' logs in that namespace; "*) pass "elsewhere it is unknown, and says why: $(field elsewhere output)";; *) fail "the reason is not said: $(field elsewhere output)";; esac

unknown() { kubectl -n "$NS" get incident "$1" -o json | jq -r '.status.conditions[]? | select(.type=="ChecksUnknown") | "\(.status) \(.lastTransitionTime)"'; }
stops() { case "$(unknown elsewhere)" in "True "*) [ "$(unknown elsewhere)" != "${1:-}" ];; *) false;; esac; } # stops [an earlier stop that doesn't count]
until_ok 300 "the check that may not read the log to stop" stops
stop1="$(unknown elsewhere)"; pass "after some runs without a verdict it stops ($stop1)"

echo "== PLANTED CONTROL: a cluster-wide right to read logs"
kubectl create clusterrolebinding e2e-planted-logs --clusterrole=incident-provider-check-logs --serviceaccount="$CHECKS_NS:incident-check" || fail "planting"
expect "$PROBE" yes "CONTROL: the review sees a planted right"
incident planted "$PROBE"; until_ok 240 "the check with the planted right" ran planted
[ "$(field planted exit)" = 1 ] || fail "CONTROL: with the right the same script gives exit $(field planted exit), not its own result: this test proves nothing"
pass "CONTROL: with the right the same script gives its own result"
kubectl delete clusterrolebinding e2e-planted-logs || fail "taking the plant away"

echo "== the missing namespace exists later"
kubectl create namespace "$LATE" || fail "namespace $LATE"; expect "$LATE" no "not before the next upgrade"
roll new >"$work/out" 2>&1 || { cat "$work/out"; fail "the upgrade after $LATE exists"; }
expect "$LATE" yes "bound by the next upgrade"; if grep -q "does not exist" "$work/out"; then fail "it is still called missing"; fi

echo "== the stopped check: the list changed, so the controller started again"
until_ok 300 "the stopped check to run again and to stop again" stops "$stop1"
[ "$(field elsewhere exit)" = 70 ] || fail "CONTROL: without the right the check gave exit $(field elsewhere exit)"
pass "CONTROL: $PROBE is still not in the list: the check ran again and stopped again ($(unknown elsewhere))"
roll new --set "checks.podLogNamespaces={$NS,$HOME_NS,$LATE,$PROBE}" >"$work/out" 2>&1 || { cat "$work/out"; fail "naming $PROBE"; }
expect "$PROBE" yes "named now"
verdict() { [ "$(field elsewhere exit)" = 1 ]; }
until_ok 300 "the stopped check to give its own result" verdict
case "$(unknown elsewhere)" in "False "*) pass "the stopped check runs again by itself and gives its own result";; *) fail "ChecksUnknown is $(unknown elsewhere)";; esac

echo "== a namespace that was named and does not exist"
rev() { helm -n "$NS" status incident-provider -o json | jq -r '"\(.version) \(.info.status)"'; }
before="$(rev)"
if roll new --set "checks.podLogNamespaces={$HOME_NS,no-such-namespace}" >"$work/out" 2>&1; then fail "a missing named namespace was accepted"; fi
grep -q "checks.podLogNamespaces names no-such-namespace, and there is no such namespace" "$work/out" || { cat "$work/out"; fail "refused, but for another reason"; }
[ "$(rev)" = "$before" ] || fail "the refused upgrade changed the release: $before -> $(rev)"
expect "$LATE" yes "nothing changed"; pass "refused before anything changed (release $before)"

echo "== an empty list: no logs anywhere"
roll new --set-json 'checks.podLogNamespaces=[]' >/dev/null || fail "the empty list"
expect "$HOME_NS" no "empty list"; expect "$NS" no "empty list"
echo "E2E PASS"
