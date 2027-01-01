//go:build integration

package incident

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// storedCase is an incident as an earlier version left it, and the only changes the first pass may make to it.
type storedCase struct {
	name   string
	req    *v1alpha1.ReanalysisRequest
	closed bool
	status func(*v1alpha1.IncidentStatus)
	want   func(*v1alpha1.Incident)
}

// TestStoredOutputEnvtest: incidents that hold what an earlier version copied from a check's output are there before the controllers
// start, as after an update. The output goes from every one of them, Resolved and Closed long ago included, and NOTHING else changes:
// each incident is compared as a whole with what it was, but for the fields named in want.
func TestStoredOutputEnvtest(t *testing.T) {
	const planted = "PLANTED-OUTPUT-7f3a"
	const sentence = "verify exited 2 on its first run, so it can never give a verdict (0 or 1)"
	const deadline = "the check was stopped at its 1m0s deadline"
	const words = "a person wrote this: " + sentence + ": " + planted
	const head = "precondition gave no verdict in 6 consecutive runs over 1h0m0s, the last exit 2"
	long := metav1.NewTime(time.Now().Add(-90 * 24 * time.Hour)).Rfc3339Copy()
	old := sentence + ": " + planted + "\nsecond line " + planted
	now := noVerdictFeedback(firstNoVerdict{script: v1alpha1.ScriptVerify, exit: 2})
	byController := &v1alpha1.ReanalysisRequest{Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: old}

	stored := func(state v1alpha1.State, cs metav1.ConditionStatus, by v1alpha1.ResolvedBy) func(*v1alpha1.IncidentStatus) {
		return func(st *v1alpha1.IncidentStatus) {
			st.State = state
			streak := &v1alpha1.NoVerdict{Runs: 6, Since: long, Last: long}
			st.LastChecks = &v1alpha1.LastChecks{
				Precondition: &v1alpha1.LastCheck{Exit: exit(2), Since: long, Output: "error: " + planted, NoVerdict: streak},
				Apply:        &v1alpha1.LastCheck{Exit: exit(0), Since: long},
				Verify:       &v1alpha1.LastCheck{Since: long, Output: deadline, NoVerdict: streak.DeepCopy()},
			}
			reason := prv1.ConditionReason(v1alpha1.ReasonPreconditionNoVerdict)
			if cs == metav1.ConditionFalse {
				reason = v1alpha1.ReasonChecksResumed
			}
			st.Conditions = append(st.Conditions, prv1.Condition{Type: v1alpha1.TypeChecksUnknown, Status: cs, Reason: reason,
				LastTransitionTime: long, Message: head + ": " + planted + stoppedSuffix})
			st.Reanalysis = &v1alpha1.Reanalysis{At: long, Count: 1, Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: old}
			if by != "" {
				st.Resolution = &v1alpha1.Resolution{By: by, At: long}
			}
		}
	}
	cleaned := func(message string) func(*v1alpha1.Incident) {
		return func(inc *v1alpha1.Incident) {
			inc.Status.LastChecks.Precondition.Output = outputNotStored
			inc.Status.LastChecks.Verify.Output = deadline + "; " + outputNotStored
			for i := range inc.Status.Conditions {
				if inc.Status.Conditions[i].Type == v1alpha1.TypeChecksUnknown {
					inc.Status.Conditions[i].Message = message
				}
			}
			inc.Status.Reanalysis.Feedback = now
			inc.Spec.Reanalysis.Feedback = now
		}
	}
	answered := func(feedback string) func(*v1alpha1.IncidentStatus) {
		return func(st *v1alpha1.IncidentStatus) {
			st.State = v1alpha1.StateOpen
			st.Reanalysis = &v1alpha1.Reanalysis{At: long, Count: 2, Cause: v1alpha1.ReanalysisCausePerson, Feedback: feedback}
		}
	}
	nothing := func(*v1alpha1.Incident) {}
	cases := []storedCase{
		{"old-open", byController, false, stored(v1alpha1.StateOpen, metav1.ConditionTrue, ""), cleaned(checksUnknownMessage(head))},
		{"old-resolved", byController, false, stored(v1alpha1.StateResolved, metav1.ConditionFalse, v1alpha1.ResolvedByVerify), cleaned(checksResumedMessage)},
		{"old-closed", byController, true, stored(v1alpha1.StateClosed, metav1.ConditionTrue, v1alpha1.ResolvedByUser), cleaned(checksUnknownMessage(head))},
		{"persons-words", &v1alpha1.ReanalysisRequest{Cause: v1alpha1.ReanalysisCausePerson, Feedback: old}, false, answered(words), nothing},
		{"persons-words-other-cause", &v1alpha1.ReanalysisRequest{Cause: v1alpha1.ReanalysisCauseCheckNoVerdict, Feedback: words}, false, answered(words), nothing},
		{"recorded-as-a-persons", nil, false, answered(old), func(inc *v1alpha1.Incident) { inc.Status.Reanalysis.Feedback = sentence + "; " + outputNotStored }},
	}

	before := map[string]*v1alpha1.Incident{}
	envSeed = func(ctx context.Context, kube client.Client) {
		for _, c := range cases {
			inc := newEnvIncident(ctx, t, kube, c.name, ptr.To(ptr.Deref(c.req, v1alpha1.ReanalysisRequest{})))
			if c.req == nil {
				patchSpec(ctx, t, kube, inc, `{"spec":{"reanalysis":null}}`)
			}
			if c.closed {
				patchSpec(ctx, t, kube, inc, `{"spec":{"closed":true}}`)
			}
			writeStatus(ctx, t, kube, inc, c.status)
			before[c.name] = get(ctx, t, kube, inc)
		}
	}
	t.Cleanup(func() { envSeed = nil })
	ctx, kube, _ := startEnvtest(t) // retention 0: nothing expires

	check := func(when string) {
		for _, c := range cases {
			want := before[c.name].DeepCopy()
			c.want(want)
			if got, w := asText(t, get(ctx, t, kube, want)), asText(t, want); got != w {
				t.Errorf("%s, %s:\n got %s\nwant %s", c.name, when, got, w)
			}
		}
	}
	for _, c := range cases {
		eventually(t, "the controller to have processed "+c.name, func() bool {
			got := get(ctx, t, kube, before[c.name])
			if c.closed {
				// The Closed controller sets no condition: its last write is the one to the spec.
				return got.Spec.Reanalysis.Feedback != old
			}
			return got.GetCondition(prv1.TypeReady).Status == metav1.ConditionTrue && len(got.Finalizers) > 0 &&
				(got.Spec.Reanalysis == nil || got.Spec.Reanalysis.Feedback != old || c.req.Cause == v1alpha1.ReanalysisCausePerson)
		})
	}
	check("once processed")
	// A later pass changes nothing more: every open incident is looked at again in this time.
	time.Sleep(3*poll + 2*time.Second)
	check("some passes later")

	// The control: the comparison sees a change of any other field.
	moved := before["old-open"].DeepCopy()
	moved.Status.LastChecks.Precondition.Since = metav1.NewTime(long.Add(time.Second))
	if asText(t, moved) == asText(t, before["old-open"]) {
		t.Error("the comparison does not see a changed time: it proves nothing")
	}
}

// asText is inc as text without what every pass of the runtime writes: the bookkeeping of the API server, its finalizer, and the
// conditions Ready and Synced.
func asText(t *testing.T, inc *v1alpha1.Incident) string {
	t.Helper()
	o := inc.DeepCopy()
	o.ResourceVersion, o.Generation, o.ManagedFields, o.Finalizers = "", 0, nil, nil
	var conds []prv1.Condition
	for _, c := range o.Status.Conditions {
		if c.Type != prv1.TypeReady && c.Type != prv1.TypeSynced {
			conds = append(conds, c)
		}
	}
	o.Status.Conditions = conds
	b, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
