package incident

import (
	"regexp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// What a check run prints is never stored: not in the Incident, its conditions, an Event, a log line or
// a reanalysis request. Where the output of an unknown result would be, the controller writes its own
// words only.
const outputNotStored = "the run's output is not stored: run the step's script to see it"

// whyNeverRan is the controller's reason for a finished check pod that carries no result of the script.
const whyNeverRan = "the check pod ended without a result of the script"

// wrapperExit is the exit code wrapper.sh ends with when the run is unknown whatever the script returned.
const wrapperExit = 70

// wrapperReasons are the controller's words for the reasons wrapper.sh can give. A script can write the same file: the
// worst it does is choose one of these sentences.
var wrapperReasons = map[string]string{
	"setup":    "the check could not be prepared in its pod",
	"noserver": "the API server did not answer before the script ran",
	"noanswer": "a kubectl call of the script got no answer from the cluster",
	"nocalls":  "the script asked the cluster nothing",
}

const reasonsPattern = `the check could not be prepared in its pod|the API server did not answer before the script ran|` +
	`a kubectl call of the script got no answer from the cluster|the script asked the cluster nothing`

var (
	// ownOutput matches exactly what outputOf writes. Anything else in lastChecks.*.output was written
	// by an earlier version and may hold what a script printed.
	ownOutput = regexp.MustCompile(`^(?:(?:the check did not finish within [0-9hmsµn.]+ of its pod's creation|` +
		`the check was stopped at its [0-9hmsµn.]+ deadline|` + whyNeverRan + `|` + reasonsPattern + `); )?` + regexp.QuoteMeta(outputNotStored) + `$`)

	// storedMessage splits a ChecksUnknown message into what the controller said and what may follow it.
	storedMessage = regexp.MustCompile(`(?s)^(\S+ gave no verdict in [0-9]+ consecutive runs over \S+, the last (?:exit [0-9]+(?:: (?:` + reasonsPattern + `))?|no exit code)).*$`)

	// storedFeedback does the same for the feedback of a CheckNoVerdict request.
	storedFeedback = regexp.MustCompile(`(?s)^((?:precondition|verify) exited [0-9]+ on its first run, so it can never give a verdict \(0 or 1\)(?:: (?:` + reasonsPattern + `))?).*$`)
)

const stoppedSuffix = "; it no longer runs: spec.applied, spec.closed or spec.reanalysis moves the incident"

// outputOf is what lastChecks.*.output holds for a run of exit: nothing for a verdict, and for an
// unknown result the controller's reason (why, never text of the run) and that the output is not stored.
func outputOf(exit *int32, why string) string {
	if known(exit) {
		return ""
	}
	if why == "" {
		return outputNotStored
	}
	return why + "; " + outputNotStored
}

// checksUnknownMessage is the message of the ChecksUnknown condition, from its first part.
func checksUnknownMessage(head string) string {
	return head + "; " + outputNotStored + stoppedSuffix
}

// noVerdictText is the feedback of a CheckNoVerdict request, from its first part.
func noVerdictText(head string) string {
	return head + "; " + outputNotStored
}

// scrubStatus takes out of inc's status what an earlier version copied there from a check's output,
// and reports whether it changed anything. Doing it again changes nothing.
func scrubStatus(inc *v1alpha1.Incident) bool {
	changed := false
	set := func(p *string, v string) {
		if *p != v {
			*p, changed = v, true
		}
	}
	if lc := inc.Status.LastChecks; lc != nil {
		for _, c := range []*v1alpha1.LastCheck{lc.Precondition, lc.Apply, lc.Verify} {
			if c != nil && c.Output != "" && !ownOutput.MatchString(c.Output) {
				set(&c.Output, outputNotStored)
			}
		}
	}
	if c := inc.GetCondition(v1alpha1.TypeChecksUnknown); c.Status == metav1.ConditionTrue {
		if m := storedMessage.FindStringSubmatch(c.Message); m != nil && c.Message != checksUnknownMessage(m[1]) {
			c.Message, changed = checksUnknownMessage(m[1]), true
			inc.SetConditions(c)
		}
	}
	if r := inc.Status.Reanalysis; r != nil && r.Cause == v1alpha1.ReanalysisCauseCheckNoVerdict {
		if m := storedFeedback.FindStringSubmatch(r.Feedback); m != nil {
			set(&r.Feedback, noVerdictText(m[1]))
		}
	}
	return changed
}

// scrubSpec does the same for a pending CheckNoVerdict request of the controller's. A person's feedback
// (cause Person, or text the controller did not write) is left as it is.
func scrubSpec(inc *v1alpha1.Incident) bool {
	r := inc.Spec.Reanalysis
	if r == nil || r.Cause != v1alpha1.ReanalysisCauseCheckNoVerdict {
		return false
	}
	m := storedFeedback.FindStringSubmatch(r.Feedback)
	if m == nil || r.Feedback == noVerdictText(m[1]) {
		return false
	}
	r.Feedback = noVerdictText(m[1])
	return true
}
