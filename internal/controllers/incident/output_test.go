package incident

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
