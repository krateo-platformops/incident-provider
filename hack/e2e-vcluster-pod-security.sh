#!/usr/bin/env bash
# Two writers of one label: the chart writes pod-security.kubernetes.io/enforce on its namespaces, and a vCluster with
# policies.podSecurityStandard writes it on EVERY namespace of the child (vcluster 0.37.9, pkg/controllers/podsecurity: when enforce
# is missing or differs it sets enforce, enforce-version, warn and warn-version). A platform that repairs drift (core-provider) then
# redeploys the release over and over. This script proves it and proves the repair, on a throw-away kind cluster with a REAL vcluster:
#   A  chart defaults: the label is fought over, the repair loop makes revisions without end
#   B  the settings empty (what a customer platform sets): after the upgrade the release is quiet for 10 minutes, with no new revision
#   C  with the settings empty a pod in the records namespace is refused, whichever label the namespace carries (the quota)
# The repair loop here is a stand-in for core-provider: `helm get manifest | kubectl diff`; when it differs, `helm upgrade`.
# Needs kind, kubectl, helm, jq, docker. Throw-away cluster only. Env: QUIET_SECONDS (default 600), FIGHT_SECONDS (default 180).
set -uo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
QUIET="${QUIET_SECONDS:-600}"; FIGHT="${FIGHT_SECONDS:-180}"; VC=0.37.9
work="$(mktemp -d)"; kc="$work/host.kubeconfig"; vkc="$work/child.kubeconfig"; fails=0; START=$(date +%s)
pass() { echo "PASS  [$(( $(date +%s) - START ))s] $*"; }
fail() { echo "FAIL  [$(( $(date +%s) - START ))s] $*"; fails=$((fails+1)); }
step() { echo; echo "== $* =="; }
cleanup() { pkill -P "${pfpid:-0}" >/dev/null 2>&1; kill "${pfpid:-0}" >/dev/null 2>&1 || true; pkill -f "port-forward svc/vc 18444:443" >/dev/null 2>&1 || true; kind delete cluster --name podsec --kubeconfig "$kc" >/dev/null 2>&1 || true; rm -rf "$work"; }
trap cleanup EXIT
waitFor() { local t=$1; shift; for _ in $(seq 1 "$t"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }
V() { local i rc; for i in 1 2 3 4 5 6 7 8 9 10; do kubectl --kubeconfig "$vkc" "$@" && return 0; rc=$?; kubectl --kubeconfig "$vkc" get --raw /readyz >/dev/null 2>&1 && return $rc; sleep 2; done; return 1; }
HV() { helm --kubeconfig "$vkc" "$@"; }
KD() { kubectl --kubeconfig "$vkc" diff --server-side --force-conflicts -f "$1"; }
cp -R "$root/helm/incident-provider" "$work/chart"; sed -i.bak 's/CHART_VERSION/0.0.0/g' "$work/chart/Chart.yaml"; rm -f "$work/chart/Chart.yaml.bak"
COMMON=(--set checks.networkPolicy.apiServerEgress=external)

step "0s. the repair loop's classifier, with a planted drift and a planted failing diff, before anything heavy"
# round() is defined further down; it is sourced from this file's own text so that the test runs the real function
eval "$(sed -n '/^round() {/,/^}/p' "$0")"
st_hv() { return 0; }; st_kd_drift() { echo "-    pod-security.kubernetes.io/enforce: baseline"; echo "+    pod-security.kubernetes.io/enforce: restricted"; return 1; }
st_kd_fail() { echo "error: server unreachable" >&2; return 2; }; st_kd_clean() { return 0; }
selftest() { # selftest <diff function> -> prints "<DRIFTS> <DIFFERR>"
  local saveHV saveKD; saveHV="$(declare -f HV)"; saveKD="$(declare -f KD)"
  HV() { st_hv "$@"; }; KD() { "$ST_KD" "$@"; }
  DRIFTS=0; DIFFERR=0; ST_KD=$1; round --set x=y >/dev/null 2>&1; echo "$DRIFTS $DIFFERR"
  eval "$saveHV"; eval "$saveKD"
}
[ "$(selftest st_kd_drift)" = "1 0" ] && pass "self-test: a planted drift is counted as a drift" || fail "self-test: planted drift read as '$(selftest st_kd_drift)'"
[ "$(selftest st_kd_fail)" = "0 1" ] && pass "self-test: a planted failing diff is counted as a diff error, not a drift" || fail "self-test: planted failing diff read as '$(selftest st_kd_fail)'"
[ "$(selftest st_kd_clean)" = "0 0" ] && pass "self-test: a clean diff counts nothing" || fail "self-test: clean diff read as '$(selftest st_kd_clean)'"
[ "$fails" = 0 ] || { echo "the classifier is wrong: nothing below can be read"; exit 1; }

step "0. kind, and a real vcluster $VC whose floor is baseline"
kind create cluster --name podsec --kubeconfig "$kc" >/dev/null 2>&1 || { fail "kind"; exit 1; }
kubectl --kubeconfig "$kc" create namespace vc >/dev/null
cat > "$work/vc.yaml" <<EOF
controlPlane:
  backingStore:
    database:
      embedded:
        enabled: true
policies:
  podSecurityStandard: baseline
EOF
helm --kubeconfig "$kc" upgrade --install vc vcluster --repo https://charts.loft.sh --version "$VC" -n vc -f "$work/vc.yaml" --wait --timeout 8m >"$work/vc.log" 2>&1 \
  && pass "vcluster installed" || { fail "vcluster install"; tail -15 "$work/vc.log"; exit 1; }
waitFor 300 sh -c "kubectl --kubeconfig '$kc' -n vc get secret vc-vc >/dev/null" || { fail "no vcluster kubeconfig"; exit 1; }
( while true; do kubectl --kubeconfig "$kc" -n vc port-forward svc/vc 18444:443 >/dev/null 2>&1; sleep 1; done ) & pfpid=$!
sleep 3
kubectl --kubeconfig "$kc" -n vc get secret vc-vc -o jsonpath='{.data.config}' | base64 -d | sed -e '/certificate-authority-data/d' -e 's#server: .*#server: https://127.0.0.1:18444\n    insecure-skip-tls-verify: true#' > "$vkc"
waitFor 180 V get ns || { fail "the child's API does not answer"; exit 1; }
pass "the child answers"

labels() { V get ns "$1" -o json 2>/dev/null | jq -c '.metadata.labels | with_entries(select(.key|startswith("pod-security")))'; }
# the LATEST revision number: helm keeps only the last 10 revisions, so counting the history caps at 10 and hides a loop
revs() { HV -n krateo-system history incident-provider -o json 2>/dev/null | jq 'map(.revision) | max'; }
# the repair loop: one round = diff the rendered release against the live objects; drift -> upgrade (a new revision)
round() { # round <helm upgrade flags...>: exit 0 of the diff = no drift, 1 = drift, more = the diff itself failed (counted apart)
  HV -n krateo-system get manifest incident-provider 2>"$work/gm.err" > "$work/manifest.yaml"
  KD "$work/manifest.yaml" >"$work/diff.txt" 2>"$work/diff.err"; local rc=$?
  if [ "$rc" = 0 ]; then return; fi
  if [ "$rc" = 1 ]; then DRIFTS=$((DRIFTS+1)); else DIFFERR=$((DIFFERR+1)); fi
  if [ $(( DRIFTS + DIFFERR )) -le 3 ]; then
    echo "     diff exit $rc; changed lines:"; grep -E '^(\+|-)' "$work/diff.txt" | head -24 | sed 's/^/       /'
    [ -s "$work/diff.err" ] && { echo "     diff stderr:"; head -5 "$work/diff.err" | sed 's/^/       /'; }
  fi
  mkdir -p "${RESULTS_DIR:-/tmp/results}" && cp "$work/diff.txt" "${RESULTS_DIR:-/tmp/results}/drift-$(date +%s).txt" 2>/dev/null
  HV upgrade incident-provider "$work/chart" -n krateo-system "$@" >"$work/upg.log" 2>&1 || { echo "     upgrade failed:"; tail -3 "$work/upg.log" | sed 's/^/       /'; }
}

step "A. chart defaults inside the child: the label is fought over, the repair loop never settles"
V create namespace krateo-system >/dev/null 2>&1
HV install incident-provider "$work/chart" -n krateo-system "${COMMON[@]}" >"$work/inst.log" 2>&1 && pass "installed with the defaults" || { fail "install"; tail -10 "$work/inst.log"; exit 1; }
sleep 15
echo "   records ns labels: $(labels krateo-incident-records)   checks ns labels: $(labels krateo-incident-checks)"
DRIFTS=0; DIFFERR=0; end=$(( $(date +%s) + FIGHT )); while [ "$(date +%s)" -lt "$end" ]; do round "${COMMON[@]}"; sleep 15; done
A_REVS=$(revs); echo "   $DRIFTS drifts ($DIFFERR diff errors) in ${FIGHT}s, latest Helm revision $A_REVS"
[ "$DRIFTS" -ge 3 ] && pass "A: with the defaults the release drifts again and again ($DRIFTS drifts, $A_REVS revisions in ${FIGHT}s)" || fail "A: the defaults did not fight ($DRIFTS drifts): this proof shows nothing"

step "B. the settings empty: one upgrade, then ${QUIET}s without a new revision"
HV upgrade incident-provider "$work/chart" -n krateo-system "${COMMON[@]}" --set apply.recordsNamespacePodSecurity= --set checks.namespacePodSecurity= >"$work/up.log" 2>&1 && pass "upgraded with both settings empty" || { fail "upgrade"; tail -10 "$work/up.log"; exit 1; }
sleep 30
echo "   records ns labels: $(labels krateo-incident-records)   checks ns labels: $(labels krateo-incident-checks)"
EMPTY=(--set apply.recordsNamespacePodSecurity= --set checks.namespacePodSecurity=)
# settle: a few rounds, the first may still repair what the previous state left
DRIFTS=0; DIFFERR=0; for _ in 1 2 3 4; do round "${COMMON[@]}" "${EMPTY[@]}"; sleep 10; done
REV0=$(revs); echo "   settled at revision $REV0 ($DRIFTS drifts, $DIFFERR diff errors while settling)"
DRIFTS=0; DIFFERR=0; end=$(( $(date +%s) + QUIET )); while [ "$(date +%s)" -lt "$end" ]; do round "${COMMON[@]}" "${EMPTY[@]}"; sleep 15; done
REV1=$(revs)
[ "$DRIFTS" = 0 ] && [ "$DIFFERR" = 0 ] && [ "$REV1" = "$REV0" ] && pass "B: no drift and no new Helm revision in ${QUIET}s (revision $REV0 -> $REV1)" || fail "B: $DRIFTS drifts, $DIFFERR diff errors, revision $REV0 -> $REV1 in ${QUIET}s"
labels_now="$(labels krateo-incident-records)"
echo "$labels_now" | grep -q '"pod-security.kubernetes.io/enforce":"baseline"' && pass "B: the platform's own label (baseline) stands on the records namespace: $labels_now" || fail "B: records namespace labels: $labels_now"

step "C. no pod in the records namespace, whichever label wins"
out="$(V -n krateo-incident-records run p --image=docker.io/library/busybox:1.36 --restart=Never -- sleep 60 2>&1)"
echo "$out" | grep -qi "exceeded quota\|forbidden" && pass "C: a pod in the records namespace is refused: $(echo "$out" | head -1 | cut -c1-160)" || fail "C: the pod was not refused: $out"
V label ns krateo-incident-records pod-security.kubernetes.io/enforce=privileged --overwrite >/dev/null 2>&1
out="$(V -n krateo-incident-records run p2 --image=docker.io/library/busybox:1.36 --restart=Never -- sleep 60 2>&1)"
echo "$out" | grep -qi "exceeded quota\|forbidden" && pass "C: still refused with the label set to privileged" || fail "C: with privileged the pod was not refused: $out"

echo; [ "$fails" = 0 ] && echo "ALL PASSED" || echo "$fails FAILED"
exit $([ "$fails" = 0 ] && echo 0 || echo 1)
