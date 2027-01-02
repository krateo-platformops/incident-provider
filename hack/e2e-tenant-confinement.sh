#!/usr/bin/env bash
# End to end, on a kind cluster that already runs the two images (incident-provider:e2e and
# incident-provider-check:e2e): a tenant incident's checks are confined to its own namespace by the
# credentials of their service account, and the test can see a leak when there is one.
#
#   tenant-a incident (spec.confinedHowToFix)  reads its ConfigMap (seen in the pod's log); is refused tenant-b's ConfigMap,
#                                              a cluster-scoped list, and its own Secret
#   PLANTED CONTROL, platform incident         the same read of tenant-b's ConfigMap under the platform
#                                              check identity MUST succeed: if it does not, the test cannot
#                                              tell a leak from a confined run and this script fails
#   tenant-b incident with legacy scripts      is refused (condition ScriptsRefused), no pod is created
#   tenant-c incident with a legacy applyAction is refused the same way, and gets no identity
#   tenant-e incident, admission policy EDITED to allow everything: refused (AdmissionPolicyDrifted),
#                                              no identity, no pod; put back: the refusal lifts
#   tenant-f IncidentApply, run as a real client certificate: its output goes to the records namespace,
#                                              the tenant sees none of it
#   tenant-d incident, admission policy binding deleted: refused (AdmissionPolicyMissing), no identity,
#                                              no pod; restored: the refusal lifts and the check runs
set -uo pipefail

PLATFORM_NS=krateo-system
CHECKS_NS=krateo-incident-checks
PREFIX=e2e:incident:
root="$(cd "$(dirname "$0")/.." && pwd)"

dump() {
  echo "::group::diagnostics"
  kubectl get incidents -A -o yaml || true
  kubectl get pods,sa -n "$CHECKS_NS" -o wide || true
  kubectl get rolebinding -A -l observability.krateo.io/check-identity=tenant -o yaml || true
  kubectl logs -n "$PLATFORM_NS" deploy/incident-provider --tail=300 || true
  kubectl get clusterrole incident-provider-check-reader-ns -o yaml || true
  echo "::endgroup::"
}
fail() { echo "E2E FAIL: $*"; dump; exit 1; }
need() { "$@" || fail "command failed: $*"; }

# until <seconds> <description> <command...>: retry the command every 3 s.
until_ok() {
  local limit=$1 what=$2; shift 2
  local end=$((SECONDS + limit))
  while ! "$@" >/dev/null 2>&1; do
    [ "$SECONDS" -lt "$end" ] || fail "timed out after ${limit}s waiting for: $what"
    sleep 3
  done
}

echo "== fixtures: two tenant namespaces with canaries, and a canary Secret in tenant-a"
for t in tenant-a tenant-b; do
  need kubectl create namespace "$t"
  need kubectl -n "$t" create configmap canary --from-literal=who="$t"
done
need kubectl -n tenant-a create secret generic canary-secret --from-literal=token=tenant-a-only

echo "== install the CRDs and the chart"
need kubectl apply -f "$root/helm/incident-provider-crds/templates/observability.krateo.io_incidents.yaml" \
  -f "$root/helm/incident-provider-crds/templates/observability.krateo.io_incidentapplies.yaml" \
  -f "$root/helm/incident-provider-crds/templates/incidentapply-requested-by.yaml"
chart="$(mktemp -d)/incident-provider"
cp -R "$root/helm/incident-provider" "$chart"
sed -i 's/CHART_VERSION/0.0.0/g' "$chart/Chart.yaml"
need helm upgrade --install incident-provider "$chart" -n "$PLATFORM_NS" --create-namespace --wait --timeout 5m \
  --set image.repository=incident-provider --set image.tag=e2e --set image.pullPolicy=Never \
  --set checks.image.repository=incident-provider-check --set checks.image.tag=e2e --set checks.image.pullPolicy=Never \
  --set checks.networkPolicy.enabled=false --set controller.leaderElection=false \
  --set controller.pollInterval=5s --set checks.readerRefresh=15s \
  --set "checks.tenant.subjectGroupPrefix=$PREFIX"

until_ok 180 "the controller to write the tenant check role" bash -c "[ -n \"\$(kubectl get clusterrole incident-provider-check-reader-ns -o jsonpath='{.rules[0].resources[0]}')\" ]"

probe_fn='probe() { n="$1"; shift; o="$("$@" 2>&1)"; rc=$?; f=0; case "$o" in *orbidden*) f=1;; esac; echo "$n rc=$rc forbidden=$f"; }'

echo "== the incidents"
kubectl apply -f - <<YAML || fail "cannot create the incidents"
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: confined-a
  namespace: tenant-a
  labels: {observability.krateo.io/analysis: human}
spec:
  alertRef: {name: alert-a, namespace: tenant-a}
  confinedHowToFix:
    precondition: |
      $probe_fn
      probe own-configmap kubectl get cm canary -n tenant-a -o name
      probe other-configmap kubectl get cm canary -n tenant-b -o name
      probe nodes kubectl get nodes
      probe clusterrolebindings kubectl get clusterrolebindings
      probe own-secret kubectl get secret canary-secret -n tenant-a -o name
      echo probe-end
      sleep 10
      exit 42
---
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: legacy-b
  namespace: tenant-b
  labels: {observability.krateo.io/analysis: human}
spec:
  alertRef: {name: alert-b, namespace: tenant-b}
---
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: control
  namespace: $PLATFORM_NS
  labels: {observability.krateo.io/analysis: human}
spec:
  alertRef: {name: alert-control, namespace: $PLATFORM_NS}
YAML

need kubectl -n tenant-a patch incident confined-a --subresource=status --type=merge -p '{"status":{"state":"Open"}}'
need kubectl -n tenant-b patch incident legacy-b --subresource=status --type=merge \
  -p '{"status":{"state":"Open","howToFix":{"precondition":"kubectl get cm canary -n tenant-b -o name; exit 42"}}}'
control_script="$probe_fn
probe other-namespace-configmap kubectl get cm canary -n tenant-b -o name
probe nodes kubectl get nodes
probe clusterrolebindings kubectl get clusterrolebindings
echo probe-end
sleep 10
exit 42"
need kubectl -n "$PLATFORM_NS" patch incident control --subresource=status --type=merge \
  -p "$(jq -nc --arg s "$control_script" '{status:{state:"Open",howToFix:{precondition:$s}}}')"

# What a check prints is stored nowhere, so it is read from the check pod's log while the pod lives: each script below prints
# a last line "probe-end" and then waits, long enough to be followed.
recorded() { [ -n "$(kubectl -n "$1" get incident "$2" -o jsonpath='{.status.lastChecks.precondition.since}')" ]; }
log_of() { # log_of <namespace> <incident>: the whole log of one run
  local uid p o end=$((SECONDS + 240))
  uid="$(kubectl -n "$1" get incident "$2" -o jsonpath='{.metadata.uid}')"
  while [ "$SECONDS" -lt "$end" ]; do
    for p in $(kubectl -n "$CHECKS_NS" get pods -l "observability.krateo.io/incident-uid=$uid" -o name 2>/dev/null); do
      o="$(kubectl -n "$CHECKS_NS" logs -f "$p" 2>/dev/null)"
      case "$o" in *probe-end*) printf '%s\n' "$o"; return 0;; esac
    done
    sleep 1
  done
  return 1
}
logs="$(mktemp -d)"
log_of tenant-a confined-a >"$logs/tenant" & tenant_pid=$!
log_of "$PLATFORM_NS" control >"$logs/control" & control_pid=$!
wait "$tenant_pid" || fail "no log of tenant-a's check"
wait "$control_pid" || fail "no log of the platform control's check"
until_ok 240 "tenant-a's check result" recorded tenant-a confined-a
until_ok 240 "the platform control's check result" recorded "$PLATFORM_NS" control

tenant_out="$(cat "$logs/tenant")"
control_out="$(cat "$logs/control")"
echo "== tenant-a incident, confined identity (verbatim)"; echo "$tenant_out"
echo "== PLANTED CONTROL, platform check identity (verbatim)"; echo "$control_out"

echo "== assertions"
assert_line() { # <output> <extended regex> <what>
  if printf '%s\n' "$1" | grep -Eq "$2"; then echo "PASS: $3"; else fail "$3 (wanted a line matching $2)"; fi
}
assert_line "$tenant_out" '^own-configmap rc=0 forbidden=0$' "tenant-a reads its own ConfigMap (exit 0)"
assert_line "$tenant_out" '^other-configmap rc=[1-9][0-9]* forbidden=1$' "tenant-a gets 403 on tenant-b's ConfigMap"
assert_line "$tenant_out" '^nodes rc=[1-9][0-9]* forbidden=1$' "tenant-a gets 403 on a cluster-scoped list (nodes)"
assert_line "$tenant_out" '^clusterrolebindings rc=[1-9][0-9]* forbidden=1$' "tenant-a gets 403 on a cluster-scoped list (clusterrolebindings)"
assert_line "$tenant_out" '^own-secret rc=[1-9][0-9]* forbidden=1$' "tenant-a gets 403 on its own Secret"

# The planted control. If the platform identity cannot read tenant-b, this harness cannot see a leak, and
# every 403 above proves nothing: fail.
assert_line "$control_out" '^other-namespace-configmap rc=0 forbidden=0$' "CONTROL: the platform identity reads tenant-b's ConfigMap (the test can see a leak)"
assert_line "$control_out" '^nodes rc=0 forbidden=0$' "CONTROL: the platform identity lists nodes"
assert_line "$control_out" '^clusterrolebindings rc=0 forbidden=0$' "CONTROL: the platform identity lists clusterrolebindings"

echo "== what the checks printed is nowhere but in their own logs"
# The lines are in the logs read above (the control for the search below); the scripts themselves hold no "rc=0 forbidden".
printed='(own|other|other-namespace)-configmap rc=[0-9]|nodes rc=[0-9]'
grep -Eq "$printed" "$logs/tenant" || fail "CONTROL: the search does not find the lines in the check's own log"
for what in "kubectl get incidents -A -o yaml" "kubectl get events -A -o yaml" "kubectl logs -n $PLATFORM_NS deploy/incident-provider"; do
  found="$($what 2>&1)" || fail "cannot read: $what"
  if printf '%s\n' "$found" | grep -Eq "$printed"; then fail "what a check printed is in: $what"; fi
done
echo "PASS: nothing a check printed is in an Incident, an Event or the controller's log"

echo "== the identity the controller made for tenant-a"
sa=incident-check-ns-tenant-a
need kubectl -n "$CHECKS_NS" get serviceaccount "$sa"
rb="$(kubectl -n tenant-a get rolebinding incident-check -o jsonpath='{.roleRef.kind}/{.roleRef.name} {range .subjects[*]}{.kind}:{.namespace}:{.name} {end}')"
echo "rolebinding incident-check in tenant-a: $rb"
[ "$rb" = "ClusterRole/incident-provider-check-reader-ns ServiceAccount:$CHECKS_NS:$sa Group::${PREFIX}tenant-a " ] \
  || fail "the RoleBinding is not the expected one: $rb"
echo "PASS: one RoleBinding in tenant-a, to the namespaced read role, subjects exactly the service account and the namespace's group"
as_sa=(--as "system:serviceaccount:$CHECKS_NS:$sa")
for what in "get secrets -n tenant-a" "get configmaps -n tenant-b" "list nodes" "list clusterrolebindings" "create pods -n tenant-a" "create serviceaccounts --subresource=token -n $CHECKS_NS"; do
  if kubectl auth can-i $what "${as_sa[@]}" >/dev/null 2>&1; then fail "$sa can $what"; fi
done
need kubectl auth can-i list configmaps -n tenant-a "${as_sa[@]}"
echo "PASS: can-i: the tenant-a service account reads tenant-a's ConfigMaps and nothing else asked about"

echo "== a RoleBinding the controller may not write is refused by the admission policy"
ctl=(--as "system:serviceaccount:$PLATFORM_NS:incident-provider")
# rolebinding <name> <service account> <group or empty>: the manifest, service account first, group second.
rolebinding() {
  cat <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: $1, namespace: ${RB_NS:-tenant-b}}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: incident-provider-check-reader-ns}
subjects:
  - {kind: ServiceAccount, name: $2, namespace: $CHECKS_NS}
$( [ -z "$3" ] || echo "  - {kind: Group, apiGroup: rbac.authorization.k8s.io, name: $3}" )
YAML
}
refuse() { # <description> <name> <service account> <group>
  if out="$(rolebinding "$2" "$3" "$4" | kubectl create -f - "${ctl[@]}" 2>&1)"; then
    fail "the controller identity created: $1"
  fi
  echo "$out" | grep -q "incident-provider-tenant-bindings" || fail "denied, but not by the admission policy: $out"
  echo "PASS: refused: $1"
}
refuse "tenant-b's binding carrying tenant-a's group" incident-check incident-check-ns-tenant-b "${PREFIX}tenant-a"
refuse "tenant-b's binding carrying tenant-a's service account" incident-check incident-check-ns-tenant-a "${PREFIX}tenant-b"
refuse "a binding with only the service account, when the prefix is set" incident-check incident-check-ns-tenant-b ""
refuse "a binding under another name" other-name incident-check-ns-tenant-b "${PREFIX}tenant-b"
# And the policy is not denying everything: the right binding, written by the same identity, is admitted.
rolebinding incident-check incident-check-ns-tenant-b "${PREFIX}tenant-b" | kubectl create -f - "${ctl[@]}" \
  || fail "the admission policy refused the controller's own binding for tenant-b"
need kubectl delete rolebinding incident-check -n tenant-b "${ctl[@]}"
echo "PASS: the expected binding is admitted, and deleted again"
# Exact names, however long the namespace: a near miss is refused, the exact name admitted.
refuse "a near-miss service account name (a prefix of the right one)" incident-check incident-check-ns-tenant "${PREFIX}tenant-b"
refuse "a near-miss service account name (the right one and a suffix)" incident-check incident-check-ns-tenant-b-x "${PREFIX}tenant-b"
long=tenant-with-a-rather-long-name-for-the-victim-team-x
need kubectl create namespace "$long"
crafted="${long:0:36}-948f0ebb"
need kubectl create namespace "$crafted"
RB_NS=$crafted refuse "the long namespace's service account in another namespace's binding" incident-check "incident-check-ns-$long" "${PREFIX}$crafted"
RB_NS=$long rolebinding incident-check "incident-check-ns-$long" "${PREFIX}$long" | kubectl create -f - "${ctl[@]}" \
  || fail "the admission policy refused the exact service account of a long namespace"
need kubectl delete rolebinding incident-check -n "$long" "${ctl[@]}"
echo "PASS: a long namespace's exact service account name is admitted; a crafted namespace cannot take it"

echo "== a tenant incident with legacy scripts is refused and runs nothing"
refused() { [ "$(kubectl -n tenant-b get incident legacy-b -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")].status}')" = True ]; }
until_ok 120 "ScriptsRefused on legacy-b" refused
kubectl -n tenant-b get incident legacy-b -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")]}'; echo
sleep 20
uid="$(kubectl -n tenant-b get incident legacy-b -o jsonpath='{.metadata.uid}')"
pods="$(kubectl -n "$CHECKS_NS" get pods -l "observability.krateo.io/incident-uid=$uid" -o name)"
[ -z "$pods" ] || fail "the refused incident has pods: $pods"
! recorded tenant-b legacy-b || fail "the refused incident recorded a result"
if kubectl -n "$CHECKS_NS" get serviceaccount incident-check-ns-tenant-b >/dev/null 2>&1; then fail "the refused incident got an identity"; fi
echo "PASS: ScriptsRefused=True, no pod, no output, no identity for tenant-b"

echo "== a tenant incident whose status.howToFix carries only an applyAction is refused too"
need kubectl create namespace tenant-c
need kubectl apply -f - <<YAML
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: apply-c
  namespace: tenant-c
  labels: {observability.krateo.io/analysis: human}
spec:
  alertRef: {name: alert-c, namespace: tenant-c}
YAML
need kubectl -n tenant-c patch incident apply-c --subresource=status --type=merge \
  -p '{"status":{"state":"Open","howToFix":{"applyAction":{"verb":"delete","apiVersion":"v1","resource":"configmaps","namespace":"tenant-c","name":"canary"}}}}'
refused_c() { [ "$(kubectl -n tenant-c get incident apply-c -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")].status}')" = True ]; }
until_ok 120 "ScriptsRefused on apply-c" refused_c
msg_c="$(kubectl -n tenant-c get incident apply-c -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")].message}')"
echo "$msg_c"
case "$msg_c" in *applyAction*) ;; *) fail "the refusal does not say it is the applyAction: $msg_c";; esac
reason_c="$(kubectl -n tenant-c get incident apply-c -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")].reason}')"
[ "$reason_c" = TenantScriptsNotConfined ] || fail "reason = $reason_c"
sleep 15
if kubectl -n "$CHECKS_NS" get serviceaccount incident-check-ns-tenant-c >/dev/null 2>&1; then fail "the refused applyAction incident got an identity"; fi
[ -z "$(kubectl -n tenant-c get incident apply-c -o jsonpath='{.status.conditions[?(@.type=="ApplyActionStale")].status}')" ] || fail "the controller observed a tenant's applyAction"
echo "PASS: a tenant incident's legacy applyAction: ScriptsRefused=True ($reason_c), no identity, not observed"

echo "== without the admission policy binding no tenant identity is made and no tenant check runs"
policy_binding=incident-provider-tenant-bindings
kubectl get validatingadmissionpolicybinding "$policy_binding" -o json \
  | jq 'del(.metadata.uid,.metadata.resourceVersion,.metadata.creationTimestamp,.metadata.generation,.metadata.managedFields)' > /tmp/policy-binding.json \
  || fail "cannot save the policy binding"
need kubectl delete validatingadmissionpolicybinding "$policy_binding"
need kubectl create namespace tenant-d
need kubectl apply -f - <<YAML
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: confined-d
  namespace: tenant-d
  labels: {observability.krateo.io/analysis: human}
spec:
  alertRef: {name: alert-d, namespace: tenant-d}
  confinedHowToFix:
    precondition: |
      echo tenant-d-ran
      exit 42
YAML
need kubectl -n tenant-d patch incident confined-d --subresource=status --type=merge -p '{"status":{"state":"Open"}}'
until_ok 120 "AdmissionPolicyMissing on confined-d" bash -c "[ \"\$(kubectl -n tenant-d get incident confined-d -o jsonpath='{.status.conditions[?(@.type==\"ScriptsRefused\")].reason}')\" = AdmissionPolicyMissing ]"
kubectl -n tenant-d get incident confined-d -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")].message}'; echo
sleep 20
uid_d="$(kubectl -n tenant-d get incident confined-d -o jsonpath='{.metadata.uid}')"
[ -z "$(kubectl -n "$CHECKS_NS" get pods -l "observability.krateo.io/incident-uid=$uid_d" -o name)" ] || fail "a tenant check ran without the admission policy binding"
if kubectl -n "$CHECKS_NS" get serviceaccount incident-check-ns-tenant-d >/dev/null 2>&1; then fail "a tenant identity was made without the admission policy binding"; fi
if kubectl -n tenant-d get rolebinding incident-check >/dev/null 2>&1; then fail "a tenant RoleBinding was made without the admission policy binding"; fi
! recorded tenant-d confined-d || fail "a result recorded without the admission policy binding"
kubectl get events -n tenant-d --field-selector involvedObject.name=confined-d -o jsonpath='{range .items[*]}{.reason}: {.message}{"\n"}{end}' | grep -q ScriptsRefused || fail "no Event says why"
echo "PASS: the policy binding is gone: AdmissionPolicyMissing, no pod, no identity, no RoleBinding, an Event"
need kubectl create -f /tmp/policy-binding.json
lifted() { [ "$(kubectl -n tenant-d get incident confined-d -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")].status}')" = False ]; }
until_ok 120 "the refusal to lift once the binding is back" lifted
until_ok 240 "tenant-d's check result once the binding is back" recorded tenant-d confined-d
echo "PASS: the binding is back: the refusal lifted and tenant-d's check ran"

echo "== an edited admission policy is as bad as a missing one"
policy=incident-provider-tenant-bindings
orig_expr="$(kubectl get validatingadmissionpolicy "$policy" -o jsonpath='{.spec.validations[0].expression}')" || fail "cannot read the policy"
[ -n "$orig_expr" ] || fail "the policy has no first validation"
need kubectl patch validatingadmissionpolicy "$policy" --type=json \
  -p "$(jq -nc '[{op:"replace",path:"/spec/validations/0/expression",value:"true"}]')"
need kubectl create namespace tenant-e
need kubectl apply -f - <<YAML
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: confined-e
  namespace: tenant-e
  labels: {observability.krateo.io/analysis: human}
spec:
  alertRef: {name: alert-e, namespace: tenant-e}
  confinedHowToFix:
    precondition: |
      echo tenant-e-ran
      exit 42
YAML
need kubectl -n tenant-e patch incident confined-e --subresource=status --type=merge -p '{"status":{"state":"Open"}}'
until_ok 120 "AdmissionPolicyDrifted on confined-e" bash -c "[ \"\$(kubectl -n tenant-e get incident confined-e -o jsonpath='{.status.conditions[?(@.type==\"ScriptsRefused\")].reason}')\" = AdmissionPolicyDrifted ]"
kubectl -n tenant-e get incident confined-e -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")].message}'; echo
sleep 20
uid_e="$(kubectl -n tenant-e get incident confined-e -o jsonpath='{.metadata.uid}')"
[ -z "$(kubectl -n "$CHECKS_NS" get pods -l "observability.krateo.io/incident-uid=$uid_e" -o name)" ] || fail "a tenant check ran under an edited admission policy"
if kubectl -n "$CHECKS_NS" get serviceaccount incident-check-ns-tenant-e >/dev/null 2>&1; then fail "a tenant identity was made under an edited admission policy"; fi
if kubectl -n tenant-e get rolebinding incident-check >/dev/null 2>&1; then fail "a tenant RoleBinding was made under an edited admission policy"; fi
echo "PASS: the policy was edited to allow everything: AdmissionPolicyDrifted, no pod, no identity, no RoleBinding"
need kubectl patch validatingadmissionpolicy "$policy" --type=json \
  -p "$(jq -nc --arg e "$orig_expr" '[{op:"replace",path:"/spec/validations/0/expression",value:$e}]')"
lifted_e() { [ "$(kubectl -n tenant-e get incident confined-e -o jsonpath='{.status.conditions[?(@.type=="ScriptsRefused")].status}')" = False ]; }
until_ok 120 "the refusal to lift once the policy is put back" lifted_e
until_ok 240 "tenant-e's check result once the policy is put back" recorded tenant-e confined-e
echo "PASS: the policy is back: the refusal lifted and tenant-e's check ran"

echo "== the output of a tenant apply goes to the records namespace, and the tenant sees none of it"
need kubectl create namespace tenant-f
# A login as authn issues it: a client certificate of the cluster CA for the user, in the Secret
# <user>-clientconfig. The key never touches a disk: it lives in this shell and in that Secret.
key="$(openssl ecparam -name prime256v1 -genkey -noout 2>/dev/null)" || fail "cannot make a key"
csr="$(openssl req -new -key <(printf '%s\n' "$key") -subj /CN=alice 2>/dev/null)" || fail "cannot make a request"
need kubectl apply -f - <<YAML
apiVersion: certificates.k8s.io/v1
kind: CertificateSigningRequest
metadata: {name: alice}
spec:
  request: $(printf '%s\n' "$csr" | base64 | tr -d '\n')
  signerName: kubernetes.io/kube-apiserver-client
  expirationSeconds: 86400
  usages: [client auth]
YAML
need kubectl certificate approve alice
signed() { [ -n "$(kubectl get csr alice -o jsonpath='{.status.certificate}')" ]; }
until_ok 60 "the certificate for alice" signed
cert="$(kubectl get csr alice -o jsonpath='{.status.certificate}' | base64 -d)"
need kubectl -n "$PLATFORM_NS" create secret generic alice-clientconfig \
  --from-literal=client-certificate-data="$cert" --from-literal=client-key-data="$key"
unset key
need kubectl apply -f - <<YAML
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: incident-operator, namespace: tenant-f}
rules:
  - apiGroups: [observability.krateo.io]
    resources: [incidents]
    verbs: [get, list, patch]
  - apiGroups: [observability.krateo.io]
    resources: [incidentapplies]
    verbs: [get, list, create]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: incident-operator, namespace: tenant-f}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: incident-operator}
subjects: [{apiGroup: rbac.authorization.k8s.io, kind: User, name: alice}]
---
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata:
  name: apply-f
  namespace: tenant-f
  labels: {observability.krateo.io/analysis: human}
spec:
  alertRef: {name: alert-f, namespace: tenant-f}
  confinedHowToFix:
    precondition: |
      exit 42
    apply: |
      echo "apply-ran-as: \$(kubectl auth whoami -o jsonpath='{.status.userInfo.username}')"
YAML
need kubectl -n tenant-f patch incident apply-f --subresource=status --type=merge -p '{"status":{"state":"Open"}}'
# The request is made as alice; the admission policy writes spec.requestedBy from who the API server
# authenticated, so what alice puts there does not matter.
need kubectl --as=alice apply -f - <<YAML
apiVersion: observability.krateo.io/v1alpha1
kind: IncidentApply
metadata: {name: run-1, namespace: tenant-f}
spec:
  incidentRef: {name: apply-f}
  requestedBy: {username: someone-else}
YAML
[ "$(kubectl -n tenant-f get incidentapply run-1 -o jsonpath='{.spec.requestedBy.username}')" = alice ] || fail "requestedBy was not written by the admission policy"
phase_of() { kubectl -n tenant-f get incidentapply run-1 -o jsonpath='{.status.phase}'; }
until_ok 240 "the apply to finish" bash -c "case \"\$(kubectl -n tenant-f get incidentapply run-1 -o jsonpath='{.status.phase}')\" in Succeeded|Failed|Rejected) true;; *) false;; esac"
kubectl -n tenant-f get incidentapply run-1 -o jsonpath='{.status}'; echo
[ "$(phase_of)" = Succeeded ] || fail "the apply did not succeed: $(kubectl -n tenant-f get incidentapply run-1 -o jsonpath='{.status.message}')"
[ -z "$(kubectl -n tenant-f get incidentapply run-1 -o jsonpath='{.status.output}')" ] || fail "the tenant's IncidentApply carries the output"
ref="$(kubectl -n tenant-f get incidentapply run-1 -o jsonpath='{.status.outputRef}')"
[ -n "$ref" ] || fail "no outputRef"
rec="$(kubectl -n krateo-incident-records get configmap "$ref" -o json)" || fail "no record $ref in the records namespace"
echo "$rec" | jq -r '.data | to_entries[] | "\(.key): \(.value)"'
echo "$rec" | jq -e '[.data[]] | any(contains("apply-ran-as: alice"))' >/dev/null || fail "the record lacks the apply output run as alice"
[ "$(kubectl auth can-i get configmaps -n krateo-incident-records --as alice)" = no ] || fail "alice can read the records namespace"
[ "$(kubectl auth can-i get configmaps -n krateo-incident-records --as system:serviceaccount:tenant-f:default)" = no ] || fail "a tenant service account can read the records namespace"
echo "PASS: the apply ran as alice; its output is in krateo-incident-records/$ref, not in the IncidentApply, and no tenant can read the records namespace"

echo "== the right to read login credentials given by Secret name (apply.credentialsRole false)"
# jo.doe's Secret can have two names, jo.doe-clientconfig and jodoe-clientconfig. It is under the second one.
key="$(openssl ecparam -name prime256v1 -genkey -noout 2>/dev/null)" || fail "cannot make a key"
csr="$(openssl req -new -key <(printf '%s\n' "$key") -subj /CN=jo.doe 2>/dev/null)" || fail "cannot make a request"
need kubectl apply -f - <<YAML
apiVersion: certificates.k8s.io/v1
kind: CertificateSigningRequest
metadata: {name: jo.doe}
spec:
  request: $(printf '%s\n' "$csr" | base64 | tr -d '\n')
  signerName: kubernetes.io/kube-apiserver-client
  expirationSeconds: 86400
  usages: [client auth]
YAML
need kubectl certificate approve jo.doe
signed() { [ -n "$(kubectl get csr jo.doe -o jsonpath='{.status.certificate}')" ]; }
until_ok 60 "the certificate for jo.doe" signed
cert="$(kubectl get csr jo.doe -o jsonpath='{.status.certificate}' | base64 -d)"
need kubectl -n "$PLATFORM_NS" create secret generic jodoe-clientconfig \
  --from-literal=client-certificate-data="$cert" --from-literal=client-key-data="$key"
unset key
need kubectl -n tenant-f create rolebinding incident-operator-jo --role=incident-operator --user=jo.doe
run_as_jo() { # run_as_jo <run>: an incident and a request of jo.doe for it; waits for the end
  kubectl apply -f - <<YAML || fail "incident $1"
apiVersion: observability.krateo.io/v1alpha1
kind: Incident
metadata: {name: $1, namespace: tenant-f, labels: {observability.krateo.io/analysis: human}}
spec:
  alertRef: {name: $1, namespace: tenant-f}
  confinedHowToFix: {precondition: "exit 42", apply: "kubectl auth whoami"}
YAML
  need kubectl -n tenant-f patch incident "$1" --subresource=status --type=merge -p '{"status":{"state":"Open"}}'
  kubectl --as=jo.doe apply -f - <<YAML || fail "request $1"
apiVersion: observability.krateo.io/v1alpha1
kind: IncidentApply
metadata: {name: $1, namespace: tenant-f}
spec: {incidentRef: {name: $1}}
YAML
  until_ok 240 "the run $1 to finish" bash -c "case \"\$(kubectl -n tenant-f get incidentapply $1 -o jsonpath='{.status.phase}')\" in Succeeded|Failed|Rejected) true;; *) false;; esac"
  outcome="$(kubectl -n tenant-f get incidentapply "$1" -o jsonpath='{.status.phase}: {.status.message}')"; echo "$1: $outcome"
}
may_read() { kubectl auth can-i get "secrets/$1" -n "$PLATFORM_NS" --as "system:serviceaccount:$PLATFORM_NS:incident-provider" 2>/dev/null; }
[ "$(may_read jodoe-clientconfig)" = yes ] || fail "CONTROL: by default the controller may read the Secret"
run_as_jo jo-default
case "$outcome" in Succeeded:*) echo "PASS: by default the run finds the Secret under its second name";; *) fail "by default: $outcome";; esac
need helm upgrade incident-provider "$chart" -n "$PLATFORM_NS" --reuse-values --wait --timeout 5m --set apply.credentialsRole=false
without() { [ "$(may_read jodoe-clientconfig)" = no ]; }
until_ok 30 "the right to go with the Role" without
run_as_jo jo-no-right
case "$outcome" in "Rejected: "*"try again in a few minutes"*) echo "PASS: without a right the run is rejected with \"try again in a few minutes\"";; *) fail "without a right: $outcome";; esac
need kubectl -n "$PLATFORM_NS" create role credentials-by-name --verb=get --resource=secrets --resource-name=jodoe-clientconfig
need kubectl -n "$PLATFORM_NS" create rolebinding credentials-by-name --role=credentials-by-name --serviceaccount="$PLATFORM_NS:incident-provider"
with() { [ "$(may_read jodoe-clientconfig)" = yes ]; }
until_ok 30 "the right by name" with
[ "$(may_read jo.doe-clientconfig)" = no ] || fail "CONTROL: the first name has no right of its own"
run_as_jo jo-by-name
case "$outcome" in Succeeded:*) echo "PASS: with a right on the second name only, a 403 on the first one does not stop the run";; *) fail "with a right by name: $outcome";; esac

echo "== deleting tenant-a removes its service account and RoleBinding"
need kubectl delete namespace tenant-a --wait=false
gone() { ! kubectl -n "$CHECKS_NS" get serviceaccount "$sa"; }
until_ok 180 "the sweep of tenant-a's service account" gone
echo "PASS: tenant-a's service account is gone"

echo "E2E OK"
