#!/usr/bin/env bash
# The kubectl a check sees first in its PATH. It runs the real kubectl with the same arguments, standard input, standard output,
# error text and exit code, and keeps two notes for wrapper.sh in files of the check's own directory:
#   $KUBECTL_CALLS  one line for every call that asks the cluster something (not `config`, `version --client`, `help` ...)
#   $KUBECTL_FLAG   one line, the reason, for every call that got NO ANSWER from the cluster
# so that the run can be reported as unknown whatever the script made of the failure (`! kubectl get ...`, a pipeline, `|| true`),
# and also when the script never asked the cluster anything.
#
# An answer is only an exit 0, or an exit 1 whose whole error text is one of: kubectl's own rendering of a NotFound status
# ("Error from server (NotFound): ..." comes from the status reason, not from a sentence), a wait or rollout that ran out of time or
# found nothing; or an exit 1 with NO error text from `diff` ("there is a difference") or `auth can-i` ("no"). Every other exit
# code (126, 127, 137, 2 ...: kubectl did not run, was killed or failed on its own) and every other text (a connection error, a
# 401, 403, 429 or 5xx, a request that timed out, a kind the server does not know, a missing login, anything not recognised) is NO
# answer: the safe direction. The few texts matched here are pinned by tests against the kubectl of the check image.
#
# Only bash builtins and cat/mktemp/rm: the check image is Alpine with bash, kubectl and jq.
real="${KUBECTL_REAL:-}"; flag="${KUBECTL_FLAG:-}"; calls="${KUBECTL_CALLS:-}"
if [ -z "$real" ] || [ -z "$flag" ] || [ -z "$calls" ]; then echo "kubectl shim: KUBECTL_REAL, KUBECTL_FLAG and KUBECTL_CALLS are not set" >&2; exit 70; fi

# the first word that is not a flag or a flag's value is the subcommand; some subcommands never reach the cluster
sub=""; skip=0
for a in "$@"; do
  if [ "$skip" = 1 ]; then skip=0; continue; fi
  case "$a" in
    -n|--namespace|--context|--cluster|--user|--kubeconfig|-s|--server|--token|--as|--as-group|--as-uid|--request-timeout|--cache-dir|--certificate-authority|--client-certificate|--client-key|--tls-server-name|--profile|--profile-output|--log-flush-frequency|-v|--v|--vmodule|--username|--password|--disable-compression) skip=1 ;;
    -*) ;;
    *) sub="$a"; break ;;
  esac
done
local_only=0
case "$sub" in
  config|completion|help|options|plugin) local_only=1 ;;
  version) for a in "$@"; do case "$a" in --client|--client=true) local_only=1 ;; esac; done ;;
esac
[ "$local_only" = 0 ] && printf '%s\n' "$sub" >>"$calls"

err="$(mktemp /tmp/kerr.XXXXXX 2>/dev/null)" || { printf '%s\n' "could not keep the error text of a kubectl call" >>"$flag"; exec "$real" "$@"; }
"$real" "$@" 2>"$err"
rc=$?
[ -s "$err" ] && cat "$err" >&2
if [ "$rc" -ne 0 ] && [ "$local_only" = 0 ]; then
  answer=0; reason=""; clean=1; seen=0; nolog=""
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      "") ;;
      "Warning:"*) ;;
      # a refused log read is named as such, wherever it stands in the text ("Found 2 pods, using pod/x" comes before it)
      *"(Forbidden)"*'resource "pods/log"'*) clean=0; nolog="no right to read pods' logs${line##*'resource "pods/log"'}" ;;
      *"the server could not find the requested resource"*) clean=0; reason="${reason:-$line}" ;;
      "Error from server (NotFound)"*) seen=1 ;;
      "error: timed out waiting for"*) seen=1 ;;
      "error: no matching resources found"*) seen=1 ;;
      *) clean=0; reason="${reason:-$line}" ;;
    esac
  done <"$err"
  if [ "$rc" -eq 1 ] && [ "$clean" = 1 ]; then
    if [ "$seen" = 1 ]; then answer=1
    elif [ ! -s "$err" ]; then
      # exit 1 with no error text: kubectl diff found a difference, kubectl auth can-i answered no
      case "$sub" in diff) answer=1 ;; auth) for a in "$@"; do [ "$a" = can-i ] && answer=1; done ;; esac
    fi
  fi
  if [ "$answer" = 0 ]; then
    [ -z "$nolog" ] || reason="$nolog"
    [ -n "$reason" ] || reason="kubectl $sub ended with exit $rc and no error text"
    [ "$rc" -ne 1 ] && reason="exit $rc: $reason"
    printf '%s\n' "${reason:0:160}" >>"$flag"
  fi
fi
rm -f "$err"
exit "$rc"
