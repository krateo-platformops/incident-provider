//go:build integration

package incident

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// TestStoredOutputEnvtest: incidents that hold what an earlier version copied from a check's output are
// there before the controllers start, as after an update. The output goes from every one of them,
// Resolved and Closed long ago included; what a person wrote stays.
func TestStoredOutputEnvtest(t *testing.T) {
	const planted = "PLANTED-OUTPUT-7f3a"
	const person = "a person wrote this: verify exited 2 on its first run, see " + planted
	long := metav1.NewTime(time.Now().Add(-90 * 24 * time.Hour)).Rfc3339Copy()
	feedback := "verify exited 2 on its first run, so it can never give a verdict (0 or 1): " + planted + "\nsecond line " + planted

	dirty := func(state v1alpha1.State) func(*v1alpha1.IncidentStatus) {
		return func(st *v1alpha1.IncidentStatus) {
			st.State = state
			st.LastChecks = &v1alpha1.LastChecks{Precondition: &v1alpha1.LastCheck{Exit: exit(2), Since: long, Output: "error: " + planted}}
			st.Conditions = append(st.Conditions, metav1ConditionUnknown(planted, long))
			st.Reanalysis = &v1alpha1.Reanalysis{At: long, Count: 1, Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: feedback}
			if state == v1alpha1.StateResolved || state == v1alpha1.StateClosed {
				by := v1alpha1.ResolvedByVerify
				if state == v1alpha1.StateClosed {
					by = v1alpha1.ResolvedByUser
				}
				st.Resolution = &v1alpha1.Resolution{By: by, At: long}
			}
		}
	}
	seeded := map[string]*v1alpha1.Incident{}
	var persons *v1alpha1.Incident
	envSeed = func(ctx context.Context, kube client.Client) {
		for name, state := range map[string]v1alpha1.State{"old-open": v1alpha1.StateOpen, "old-resolved": v1alpha1.StateResolved, "old-closed": v1alpha1.StateClosed} {
			inc := newEnvIncident(ctx, t, kube, name, &v1alpha1.ReanalysisRequest{Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: feedback})
			if state == v1alpha1.StateClosed {
				patchSpec(ctx, t, kube, inc, `{"spec":{"closed":true}}`)
			}
			writeStatus(ctx, t, kube, inc, dirty(state))
			seeded[name] = inc
		}
		persons = newEnvIncident(ctx, t, kube, "persons-words", &v1alpha1.ReanalysisRequest{Cause: v1alpha1.ReanalysisCausePerson, Feedback: person})
		writeStatus(ctx, t, kube, persons, func(st *v1alpha1.IncidentStatus) { st.State = v1alpha1.StateOpen })
	}
	t.Cleanup(func() { envSeed = nil })
	ctx, kube, _ := startEnvtest(t) // retention 0: nothing expires

	for name, inc := range seeded {
		eventually(t, name+" no longer holds the output", func() bool {
			b, err := json.Marshal(get(ctx, t, kube, inc))
			if err != nil {
				t.Fatal(err)
			}
			var o v1alpha1.Incident
			if err := json.Unmarshal(b, &o); err != nil {
				t.Fatal(err)
			}
			o.ManagedFields = nil
			b, _ = json.Marshal(&o)
			return !strings.Contains(string(b), planted)
		})
		got := get(ctx, t, kube, inc)
		if lc := got.Status.LastChecks; lc != nil && lc.Precondition != nil && (lc.Precondition.Exit == nil || *lc.Precondition.Exit != 2) {
			t.Errorf("%s: the exit code changed: %+v", name, lc.Precondition)
		}
	}
	if got := get(ctx, t, kube, persons); got.Spec.Reanalysis == nil || got.Spec.Reanalysis.Feedback != person {
		t.Errorf("a person's feedback changed: %+v", got.Spec.Reanalysis)
	}
}

func metav1ConditionUnknown(printed string, at metav1.Time) prv1.Condition {
	return prv1.Condition{Type: v1alpha1.TypeChecksUnknown, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonPreconditionNoVerdict,
		LastTransitionTime: at, Message: "precondition gave no verdict in 6 consecutive runs over 1h0m0s, the last exit 2: " + printed +
			"; it no longer runs: spec.applied, spec.closed or spec.reanalysis moves the incident"}
}
