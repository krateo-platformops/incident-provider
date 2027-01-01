package incident

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// Every word wrapper.sh can write has a sentence, every sentence is recognised as the controller's own, and the scripts reach each word.
func TestWrapperReasons(t *testing.T) {
	for word, why := range wrapperReasons {
		if !strings.Contains(wrapperText, "note "+word) {
			t.Errorf("wrapper.sh never writes %q", word)
		}
		if got := outputOf(exit(wrapperExit), why); !ownOutput.MatchString(got) {
			t.Errorf("%q is not recognised as the controller's own", got)
		}
	}
	for _, tc := range []struct{ name, fake, script, version, want string }{
		{"no answer", "forbidden", scriptNegated, "up", "noanswer"},
		{"no call", "ok", scriptNoCluster, "up", "nocalls"},
		{"a log it may not read", "nologs", scriptNegated, "up", "nologs"},
		{"a log it may not read, one of two pods", "nologs2", scriptNegated, "up", "nologs"},
		{"no server", "ok", scriptNegated, "down", "noserver"},
		{"a verdict writes nothing", "ok", "#!/usr/bin/env bash\nkubectl get pods >/dev/null\nexit 1\n", "up", ""},
	} {
		note := filepath.Join(t.TempDir(), "note")
		runWrapped(t, true, tc.fake, tc.script, "WRAPPER_NOTE="+note, "FAKE_VERSION="+tc.version)
		b, err := os.ReadFile(note)
		if err != nil && tc.want != "" {
			t.Errorf("%s: %v", tc.name, err)
		}
		if string(b) != tc.want {
			t.Errorf("%s: the wrapper wrote %q, want %q", tc.name, b, tc.want)
		}
	}
}

// Removing stored output leaves the controller's own texts as they are, or every pass would write the incident again.
func TestScrubKeepsOwnTexts(t *testing.T) {
	c := cfg
	c.NoVerdictRuns = 1
	for _, why := range []string{"", wrapperReasons["noanswer"]} {
		inc := newIncident(v1alpha1.StateOpen)
		record(inc, c, result{script: v1alpha1.ScriptPrecondition, exit: exit(70), why: why, at: t0}, t0.Add(time.Second))
		inc.Status.Reanalysis = &v1alpha1.Reanalysis{Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: noVerdictFeedback(firstNoVerdict{script: v1alpha1.ScriptVerify, exit: 70, why: why})}
		inc.Spec.Reanalysis = &v1alpha1.ReanalysisRequest{Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: inc.Status.Reanalysis.Feedback}
		if m := inc.GetCondition(v1alpha1.TypeChecksUnknown).Message; why != "" && !strings.Contains(m, why) {
			t.Errorf("the message %q lacks the reason", m)
		}
		if scrubStatus(inc) || scrubSpec(inc) {
			t.Errorf("why %q: the controller's own text was changed: %+v", why, inc.Status)
		}
		inc.Status.LastChecks.Precondition.Output = "PLANTED"
		inc.Spec.Reanalysis.Feedback += "\nPLANTED"
		if !scrubStatus(inc) || !scrubSpec(inc) || inc.Status.LastChecks.Precondition.Output != outputNotStored || strings.Contains(inc.Spec.Reanalysis.Feedback, "PLANTED") {
			t.Errorf("why %q: planted output was left: %+v %+v", why, inc.Status.LastChecks.Precondition, inc.Spec.Reanalysis)
		}
	}
}

// A run without an exit code keeps the controller's reason in the message, and the next pass leaves that message as it is.
func TestChecksUnknownNamesTheReasonWithoutAnExitCode(t *testing.T) {
	c := cfg
	c.NoVerdictRuns = 1
	for _, why := range []string{
		"the check did not finish within 3m0s of its pod's creation",
		"the check was stopped at its 1m30s deadline",
		whyNeverRan,
	} {
		inc := newIncident(v1alpha1.StateOpen)
		record(inc, c, result{script: v1alpha1.ScriptPrecondition, why: why, at: t0}, t0.Add(time.Second))
		m := inc.GetCondition(v1alpha1.TypeChecksUnknown).Message
		if !strings.Contains(m, "the last no exit code; "+why+"; "+outputNotStored) {
			t.Errorf("the message %q lacks the reason %q", m, why)
		}
		if scrubStatus(inc) {
			t.Errorf("the controller's own message was changed to %q", inc.GetCondition(v1alpha1.TypeChecksUnknown).Message)
		}
	}
}

// The reason never follows the exit code after a colon: programs that read the message cut off what comes after one. A reason an earlier
// version stored that way is kept, after a semicolon.
func TestChecksUnknownReasonIsNotReadAsOutput(t *testing.T) {
	c := cfg
	c.NoVerdictRuns = 1
	for _, tc := range []struct {
		exit *int32
		last string
		why  string
	}{
		{exit(wrapperExit), "the last exit 70", ""},
		{exit(wrapperExit), "the last exit 70", wrapperReasons["noanswer"]},
		{nil, "the last no exit code", ""},
		{nil, "the last no exit code", "the check was stopped at its 20s deadline"},
	} {
		inc := newIncident(v1alpha1.StateOpen)
		record(inc, c, result{script: v1alpha1.ScriptPrecondition, exit: tc.exit, why: tc.why, at: t0}, t0.Add(time.Second))
		m := inc.GetCondition(v1alpha1.TypeChecksUnknown).Message
		if !strings.Contains(m, tc.last+"; ") || strings.Contains(m, tc.last+": ") || !strings.Contains(m, tc.why) {
			t.Errorf("exit %q, reason %q: got the message %q", tc.last, tc.why, m)
		}
		if tc.why == "" {
			continue
		}
		old := strings.Replace(m, tc.last+"; ", tc.last+": ", 1)
		if got := cleanMessage(old, metav1.ConditionTrue); old == m || got != m {
			t.Errorf("the stored message %q became %q, want %q", old, got, m)
		}
	}
}

// What an earlier version stored goes whatever its words are: known words keep their first part, unknown ones are replaced as a whole.
func TestScrubStoredTexts(t *testing.T) {
	const planted = "PLANTED\nsecond line"
	message := func(st metav1.ConditionStatus, m string) *v1alpha1.Incident {
		inc := newIncident(v1alpha1.StateOpen)
		inc.SetConditions(prv1.Condition{Type: v1alpha1.TypeChecksUnknown, Status: st, Reason: v1alpha1.ReasonPreconditionNoVerdict, Message: m, LastTransitionTime: at(0)})
		return inc
	}
	for _, tc := range []struct {
		name string
		st   metav1.ConditionStatus
		in   string
		want string
	}{
		{"0.8.0 to 0.22.1, an exit code", metav1.ConditionTrue, "verify gave no verdict in 6 consecutive runs over 1h0m0s, the last exit 2: " + planted + stoppedSuffix,
			checksUnknownMessage("verify gave no verdict in 6 consecutive runs over 1h0m0s, the last exit 2")},
		{"0.8.0 to 0.22.1, no exit code", metav1.ConditionTrue, "precondition gave no verdict in 6 consecutive runs over 24h0m0s, the last no exit code: " + planted + stoppedSuffix,
			checksUnknownMessage("precondition gave no verdict in 6 consecutive runs over 24h0m0s, the last no exit code")},
		{"words no release used", metav1.ConditionTrue, "stopped: " + planted, checksUnknownMessage(unknownMessageHead)},
		{"False with an old message", metav1.ConditionFalse, "verify gave no verdict in 6 consecutive runs over 1h0m0s, the last exit 2: " + planted, checksResumedMessage},
		{"Unknown with an old message", metav1.ConditionUnknown, planted, checksResumedMessage},
	} {
		inc := message(tc.st, tc.in)
		if !scrubStatus(inc) {
			t.Errorf("%s: nothing was changed", tc.name)
		}
		c := inc.GetCondition(v1alpha1.TypeChecksUnknown)
		if c.Message != tc.want || c.Status != tc.st || !c.LastTransitionTime.Equal(ptrTime(at(0))) {
			t.Errorf("%s: got %+v, want the message %q and nothing else changed", tc.name, c, tc.want)
		}
		if scrubStatus(inc) {
			t.Errorf("%s: a second pass changed it again: %q", tc.name, inc.GetCondition(v1alpha1.TypeChecksUnknown).Message)
		}
	}

	for in, want := range map[string]string{
		"verify exited 2 on its first run, so it can never give a verdict (0 or 1): " + planted: noVerdictText("verify exited 2 on its first run, so it can never give a verdict (0 or 1)"),
		"other words: " + planted: noVerdictText(unknownFeedbackHead),
	} {
		inc := newIncident(v1alpha1.StateOpen)
		inc.Spec.Reanalysis = &v1alpha1.ReanalysisRequest{Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: in}
		inc.Status.Reanalysis = &v1alpha1.Reanalysis{Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: in}
		if !scrubStatus(inc) || !scrubSpec(inc) || inc.Status.Reanalysis.Feedback != want || inc.Spec.Reanalysis.Feedback != want {
			t.Errorf("feedback %q: got %q and %q, want %q", in, inc.Status.Reanalysis.Feedback, inc.Spec.Reanalysis.Feedback, want)
		}
		if scrubStatus(inc) || scrubSpec(inc) {
			t.Errorf("feedback %q: a second pass changed it again", in)
		}
		// the control: the same words from a person stay
		inc.Spec.Reanalysis = &v1alpha1.ReanalysisRequest{Cause: v1alpha1.ReanalysisCausePerson, Feedback: in}
		if scrubSpec(inc) || inc.Spec.Reanalysis.Feedback != in {
			t.Errorf("a person's feedback was changed to %q", inc.Spec.Reanalysis.Feedback)
		}
	}
}

func ptrTime(t metav1.Time) *metav1.Time { return &t }
