package incident

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/utils/ptr"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// A check that got no answer from the cluster is reported as unknown. These tests run the real wrapper.sh and kubectl shim with bash,
// a fake kubectl that behaves as the cluster would in each case, and scripts written the way scripts get written: some handle a
// failure properly (`|| exit 2`), some turn it into a verdict without meaning to (`! kubectl get`, a pipeline).

// fakeKubectl answers by $FAKE: ok, unreachable, forbidden, internal, notserved, notfound, waittimeout, nomatch, login, unknown,
// flap (the first call answers, every later one finds no server). `get --raw /version` answers unless $FAKE_VERSION is down.
const fakeKubectl = `#!/usr/bin/env bash
if [ "$1" = get ] && [ "$2" = --raw ]; then
  [ "${FAKE_VERSION:-up}" = up ] && { echo '{"major":"1"}'; exit 0; }
  echo "Unable to connect to the server: dial tcp 10.3.0.1:443: connect: connection refused" >&2; exit 1
fi
mode="${FAKE:-ok}"
if [ "$mode" = flap ]; then
  if [ -e "$FAKE_STATE" ]; then mode=unreachable; else : >"$FAKE_STATE"; mode=ok; fi
fi
case "$mode" in
  ok) echo "pods-listing"; exit 0 ;;
  unreachable) echo "Unable to connect to the server: dial tcp 10.3.0.1:443: connect: connection refused" >&2; exit 1 ;;
  forbidden) echo 'Error from server (Forbidden): pods is forbidden: User "system:serviceaccount:x:y" cannot list resource "pods" in API group "" at the cluster scope' >&2; exit 1 ;;
  internal) echo 'Error from server (InternalError): an error on the server ("") has prevented the request from succeeding' >&2; exit 1 ;;
  notserved) echo 'error: the server doesn'"'"'t have a resource type "foos"' >&2; exit 1 ;;
  notfound) echo 'Error from server (NotFound): pods "x" not found' >&2; exit 1 ;;
  waittimeout) echo "error: timed out waiting for the condition on pods/x" >&2; exit 1 ;;
  nomatch) echo "error: no matching resources found" >&2; exit 1 ;;
  login) echo "error: You must be logged in to the server (Unauthorized)" >&2; exit 1 ;;
  unknown) echo "some failure nobody has seen before" >&2; exit 1 ;;
  unauthorized) echo "Error from server (Unauthorized): the server has asked for the client to provide credentials" >&2; exit 1 ;;
  toomany) echo "Error from server (TooManyRequests): the server has received too many requests and has asked us to try again later" >&2; exit 1 ;;
  timeout) echo "Error from server (Timeout): the server was unable to return a response in the time allotted" >&2; exit 1 ;;
  killed) exit 137 ;;
  nologs) echo 'Error from server (Forbidden): pods "x" is forbidden: User "system:serviceaccount:x:y" cannot get resource "pods/log" in API group "" in the namespace "n"' >&2; exit 1 ;;
  nologs2) printf 'Found 2 pods, using pod/x\nError from server (Forbidden): pods "x" is forbidden: User "system:serviceaccount:x:y" cannot get resource "pods/log" in API group "" in the namespace "n"\n' >&2; exit 1 ;;
  notfound2) echo 'Error from server (NotFound): pods "x" not found' >&2; exit 2 ;;
  rawunserved) echo "Error from server (NotFound): the server could not find the requested resource" >&2; exit 1 ;;
  mixed) printf 'Error from server (NotFound): pods "x" not found\nError from server (Forbidden): pods "y" is forbidden\n' >&2; exit 1 ;;
  authno) echo "no"; exit 1 ;;
  diff1) echo "-a"; echo "+b"; exit 1 ;;
esac
exit 3
`

// runWrapped runs script through wrapper.sh, or directly (wrapper false), with the fake kubectl first in the PATH, and returns the exit
// code and the combined output.
func runWrapped(t *testing.T, wrapper bool, fake, script string, env ...string) (int, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"bin/kubectl": fakeKubectl, "wrapper.sh": wrapperText, "kubectl": shimText, "check.sh": script} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{filepath.Join(dir, "check.sh")}
	if wrapper {
		args = []string{filepath.Join(dir, "wrapper.sh"), filepath.Join(dir, "check.sh")}
	}
	cmd := exec.Command("bash", args...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "WRAPPER_DIR="+filepath.Join(dir, "shim"), "FAKE="+fake, "FAKE_STATE="+filepath.Join(dir, "state"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("running the check: %v\n%s", err, out)
		}
		code = ee.ExitCode()
	}
	return code, string(out)
}

const (
	scriptNegated   = "#!/usr/bin/env bash\n! kubectl get pods -n x\n"
	scriptPipeline  = "#!/usr/bin/env bash\nkubectl get pods -n x | cat | grep -q pods-listing\ntest $? -ne 0\n"
	scriptHandled   = "#!/usr/bin/env bash\nv=$(kubectl get pods -n x) || exit 2\n[[ -n $v ]] || exit 0\nexit 1\n"
	scriptNoCluster = "#!/usr/bin/env bash\nexit 1\n"
	scriptWait      = "#!/usr/bin/env bash\nkubectl wait pod/x --for=condition=Ready --timeout=1s >/dev/null || exit 1\nexit 0\n"
)

// Today, with no wrapper, a script that negates a failed read says the problem is gone. This is the fault.
func TestUnreachableServerReadsAsGoneWithoutTheWrapper(t *testing.T) {
	for _, fake := range []string{"unreachable", "forbidden", "internal", "notserved", "login"} {
		if code, out := runWrapped(t, false, fake, scriptNegated); code != 0 {
			t.Errorf("%s: without the wrapper the script exits %d (%s); the test expects the fault it documents, exit 0", fake, code, out)
		}
	}
}

func TestACheckThatCouldNotReachTheClusterIsUnknown(t *testing.T) {
	for _, fake := range []string{"unreachable", "forbidden", "internal", "notserved", "login", "unknown", "unauthorized", "toomany", "timeout", "killed", "notfound2", "rawunserved", "mixed", "nologs", "nologs2"} {
		for name, script := range map[string]string{"negated": scriptNegated, "pipeline": scriptPipeline, "handled": scriptHandled} {
			code, out := runWrapped(t, true, fake, script)
			if code != 70 {
				t.Errorf("%s / %s: exit %d, want 70 (unknown); output:\n%s", fake, name, code, out)
			}
			if known(ptr.To(int32(code))) {
				t.Errorf("%s / %s: exit %d would be read as a verdict", fake, name, code)
			}
			if !strings.Contains(out, "unknown") {
				t.Errorf("%s / %s: the output does not say why:\n%s", fake, name, out)
			}
		}
	}
}

func TestAnAnswerStaysAnAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, fake, script string
		want               int
	}{
		{"a reachable server, the script says gone", "ok", "#!/usr/bin/env bash\nkubectl get pods >/dev/null\nexit 0\n", 0},
		{"a reachable server, the script says holds", "ok", "#!/usr/bin/env bash\nkubectl get pods >/dev/null\nexit 1\n", 1},
		{"NotFound is an answer: the object is gone", "notfound", scriptNegated, 0},
		{"a wait that ran out of time is an answer", "waittimeout", scriptWait, 1},
		{"a rollout or wait with nothing matching is an answer", "nomatch", scriptNegated, 0},
		{"auth can-i answering no is an answer", "authno", "#!/usr/bin/env bash\nkubectl auth can-i get pods\n", 1},
		{"diff finding a difference is an answer", "diff1", "#!/usr/bin/env bash\nkubectl diff -f x.yaml >/dev/null\n", 1},
		{"a script that treats NotFound as gone keeps its result", "notfound", "#!/usr/bin/env bash\nkubectl get pods x -n y >/dev/null 2>&1 || exit 0\nexit 1\n", 0},
	} {
		if code, out := runWrapped(t, true, tc.fake, tc.script); code != tc.want {
			t.Errorf("%s: exit %d, want %d; output:\n%s", tc.name, code, tc.want, out)
		}
	}
}

// A script that ends with 0 or 1 without having asked the cluster anything says nothing about the cluster.
func TestAScriptThatAskedTheClusterNothingIsUnknown(t *testing.T) {
	for name, script := range map[string]string{
		"no kubectl at all":             scriptNoCluster,
		"only kubectl config":           "#!/usr/bin/env bash\nkubectl config view >/dev/null\nexit 0\n",
		"only kubectl version --client": "#!/usr/bin/env bash\nkubectl version --client >/dev/null\nexit 1\n",
		"only kubectl help":             "#!/usr/bin/env bash\nkubectl -n x help >/dev/null\nexit 0\n",
	} {
		code, out := runWrapped(t, true, "ok", script)
		if code != 70 || !strings.Contains(out, "the check asked the cluster nothing") {
			t.Errorf("%s: exit %d, want 70 with its own sentence; output:\n%s", name, code, out)
		}
	}
	// a flag before the subcommand and a resource named config are still questions to the cluster
	for name, script := range map[string]string{
		"a flag and its value before the subcommand": "#!/usr/bin/env bash\nkubectl -n config get pods >/dev/null\nexit 1\n",
		"a resource named config":                    "#!/usr/bin/env bash\nkubectl get configmap config >/dev/null\nexit 1\n",
	} {
		if code, out := runWrapped(t, true, "ok", script); code != 1 {
			t.Errorf("%s: exit %d, want 1; output:\n%s", name, code, out)
		}
	}
}

func TestTheProbeComesBeforeTheScript(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	code, out := runWrapped(t, true, "ok", "#!/usr/bin/env bash\ntouch "+marker+"\nexit 0\n", "FAKE_VERSION=down")
	if code != 70 {
		t.Errorf("exit %d, want 70; output:\n%s", code, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the script ran although the API server did not answer before it")
	}
	if !strings.Contains(out, "did not answer before the check ran") {
		t.Errorf("the output does not say why:\n%s", out)
	}
}

func TestAServerThatAnswersFirstAndThenGoesAwayIsUnknown(t *testing.T) {
	script := "#!/usr/bin/env bash\nkubectl get pods >/dev/null\n! kubectl get deployments\n"
	if code, out := runWrapped(t, true, "flap", script); code != 70 {
		t.Errorf("exit %d, want 70; output:\n%s", code, out)
	}
}

func TestCallsInTheBackgroundAndInParallelAreAllRecorded(t *testing.T) {
	script := "#!/usr/bin/env bash\nfor i in 1 2 3 4 5 6 7 8; do kubectl get pods >/dev/null 2>&1 & done\nwait\nexit 0\n"
	code, out := runWrapped(t, true, "unreachable", script)
	if code != 70 {
		t.Errorf("exit %d, want 70; output:\n%s", code, out)
	}
}

func TestTheShimPassesArgumentsOutputErrorsAndExitCodeThrough(t *testing.T) {
	script := "#!/usr/bin/env bash\nout=$(kubectl get pods -n x 2>/tmp/stderr-$$); rc=$?\necho \"rc=$rc out=$out err=$(cat /tmp/stderr-$$)\"\nrm -f /tmp/stderr-$$\nexit 0\n"
	_, out := runWrapped(t, true, "notfound", script)
	if !strings.Contains(out, `rc=1 out= err=Error from server (NotFound): pods "x" not found`) {
		t.Errorf("the call did not come through unchanged:\n%s", out)
	}
	_, out = runWrapped(t, true, "ok", script)
	if !strings.Contains(out, "rc=0 out=pods-listing err=") {
		t.Errorf("the call did not come through unchanged:\n%s", out)
	}
}

func TestOnlyChecksAreWrapped(t *testing.T) {
	p := pods
	inc := newIncident(v1alpha1.StateOpen)
	want := []string{"bash", "/check/wrapper.sh", "/check/check.sh"}
	for name, pod := range map[string][]string{"check": p.Pod(inc, v1alpha1.ScriptVerify, t0).Spec.Containers[0].Command, "probe": p.ProbePod(inc).Spec.Containers[0].Command} {
		if strings.Join(pod, " ") != strings.Join(want, " ") {
			t.Errorf("%s pod runs %v, want %v", name, pod, want)
		}
	}
	apply := p.ApplyPod(newApply("a", policyAt), time.Minute)
	if got := strings.Join(apply.Spec.Containers[0].Command, " "); got != "bash /check/check.sh" {
		t.Errorf("an apply pod runs %q: it is not a check and is not wrapped", got)
	}
	cm := p.ConfigMap(inc, p.Pod(inc, v1alpha1.ScriptVerify, t0), v1alpha1.ScriptVerify)
	if cm.Data[wrapperKey] == "" || cm.Data[shimKey] == "" || cm.Data[scriptKey] != scriptBody(testTenancy, inc, v1alpha1.ScriptVerify) {
		t.Errorf("the check's ConfigMap must hold the script, the wrapper and the shim: %v", keys(cm.Data))
	}
	if acm := p.ApplyConfigMap(newApply("a", policyAt), apply, "x"); acm.Data[wrapperKey] != "" {
		t.Error("an apply's ConfigMap carries the wrapper")
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
