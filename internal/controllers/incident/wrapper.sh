#!/usr/bin/env bash
# What a check pod runs: wrapper.sh <script>. The script's result counts only if the cluster ANSWERED every kubectl call the
# script made; otherwise the run ends with exit 70, which the controller reads as "unknown" (only 0 and 1 are verdicts), and
# the last line says why. A check that got no answer from the cluster is reported as unknown, not as the script's own result.
#   1. ask the API server a question every identity may ask (/version) before the script runs; no answer: unknown
#   2. run the script with a kubectl first in its PATH (the shim next to this file) that records calls that got no answer
#   3. any call without an answer: exit 70, whatever the script returned; a script that asked the cluster nothing: exit 70 too
# Not covered: a kubectl called by its absolute path, and a call still running in the background when the script ends.
# What the run printed is stored nowhere, so the reason of an exit 70 also goes to the controller as ONE fixed word in the
# container's termination message (note, below); the controller knows the words and ignores any other text there.
script="${1:?usage: wrapper.sh <script>}"
note() { printf '%s' "$1" 2>/dev/null >"${WRAPPER_NOTE:-/dev/termination-log}" || true; }
here="${0%/*}"
dir="${WRAPPER_DIR:-/tmp/.shim}"
real="$(command -v kubectl)" || { echo "the check cannot run: kubectl is not in the image" >&2; note setup; exit 70; }
mkdir -p "$dir" && cp "$here/kubectl" "$dir/kubectl" && chmod 0755 "$dir/kubectl" || { echo "the check cannot run: no room for its kubectl shim" >&2; note setup; exit 70; }
flag="$dir/noanswer"; calls="$dir/calls"; : >"$flag"; : >"$calls"
ok=0; probeerr=""
limit=(); command -v timeout >/dev/null && limit=(timeout 10)
for _ in 1 2; do
  # no --request-timeout here: with that flag kubectl stops using the pod's in-cluster configuration and dials localhost:8080
  if probeerr="$(${limit[@]+"${limit[@]}"} "$real" get --raw /version 2>&1 >/dev/null)"; then ok=1; break; fi
  sleep 1
done
if [ "$ok" = 0 ]; then
  read -r first <<<"$probeerr"
  token=missing; [ -r /var/run/secrets/kubernetes.io/serviceaccount/token ] && token=present
  echo "the API server did not answer before the check ran, so the result is unknown: ${first:0:160} (kubectl ${real}, KUBERNETES_SERVICE_HOST ${KUBERNETES_SERVICE_HOST:-unset}, service account token ${token})" >&2
  note noserver
  exit 70
fi
export KUBECTL_REAL="$real" KUBECTL_FLAG="$flag" KUBECTL_CALLS="$calls"
PATH="$dir:$PATH" bash "$script"
rc=$?
if [ -s "$flag" ]; then
  read -r first <"$flag"
  case "$first" in *"no right to read pods' logs"*)
    echo "this check may not read pods' logs in that namespace, so the result is unknown whatever the script returned (exit $rc): ${first:0:160}" >&2
    note nologs
    exit 70 ;;
  esac
  echo "a kubectl call of this check got no answer from the cluster, so the result is unknown whatever the script returned (exit $rc): ${first:0:160}" >&2
  note noanswer
  exit 70
fi
if [ ! -s "$calls" ]; then
  echo "the check asked the cluster nothing, so the result is unknown whatever the script returned (exit $rc)" >&2
  note nocalls
  exit 70
fi
exit "$rc"
