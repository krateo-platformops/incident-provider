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
	"nologs":   "the script may not read pods' logs in that namespace",
}

// wrapperPattern matches the sentences of wrapperReasons, which go with exit code wrapperExit.
const wrapperPattern = `the check could not be prepared in its pod|the API server did not answer before the script ran|` +
	`a kubectl call of the script got no answer from the cluster|the script asked the cluster nothing|` +
	`the script may not read pods' logs in that namespace`

// noExitPattern matches the controller's reasons for a run without an exit code (resultOf).
const noExitPattern = `the check did not finish within [0-9hmsµn.]+ of its pod's creation|` +
	`the check was stopped at its [0-9hmsµn.]+ deadline|` + whyNeverRan

var (
	// ownOutput matches exactly what outputOf writes. Anything else in lastChecks.*.output was written
	// by an earlier version and may hold what a script printed.
	ownOutput = regexp.MustCompile(`^(?:(?:` + noExitPattern + `|` + wrapperPattern + `); )?` + regexp.QuoteMeta(outputNotStored) + `$`)

	// storedMessage splits a ChecksUnknown message into what the controller said and what may follow it. Every
	// release that wrote one (0.8.0 to 0.22.1) used these words.
	storedMessage = regexp.MustCompile(`(?s)^(` + unknownMessageHead + `|\S+ gave no verdict in [0-9]+ consecutive runs over \S+, the last (?:exit [0-9]+(?:[:;] (?:` + wrapperPattern + `))?|no exit code(?:[:;] (?:` + noExitPattern + `))?)).*$`)

	// oldReasonMark is how those releases went on after the exit code. Programs that read the message take all that follows it for a
	// run's output and cut it off, so the controller's own reason comes after a semicolon.
	oldReasonMark = regexp.MustCompile(`, the last (exit [0-9]+|no exit code): `)

	// storedFeedback does the same for the feedback of a CheckNoVerdict request (0.17.0 to 0.22.1).
	storedFeedback = regexp.MustCompile(`(?s)^(` + unknownFeedbackHead + `|(?:precondition|verify) exited [0-9]+ on its first run, so it can never give a verdict \(0 or 1\)(?:: (?:` + wrapperPattern + `))?).*$`)
)

// checksResumedMessage is the message of ChecksUnknown once it is False.
const checksResumedMessage = "the script that gave no verdict is no longer current"

// What a text becomes when its place says the controller wrote it but its words are none the controller
// is known to have used: such a text is replaced as a whole, never kept.
const (
	unknownMessageHead  = "the script gave no verdict"
	unknownFeedbackHead = "a check gave no verdict on its first run"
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

// cleanMessage is the ChecksUnknown message m without what a run printed, for a condition of status st.
// Only the controller writes this condition, so a message in other words than its own is replaced; empty stays empty.
func cleanMessage(m string, st metav1.ConditionStatus) string {
	if m == "" {
		return ""
	}
	if st != metav1.ConditionTrue {
		return checksResumedMessage
	}
	if p := storedMessage.FindStringSubmatch(m); p != nil {
		return checksUnknownMessage(oldReasonMark.ReplaceAllString(p[1], ", the last $1; "))
	}
	return checksUnknownMessage(unknownMessageHead)
}

// cleanFeedback is the feedback f of a CheckNoVerdict request without what a run printed. The controller
// files these requests, so feedback in other words than its own is replaced; empty stays empty.
func cleanFeedback(f string) string {
	if f == "" {
		return ""
	}
	if p := storedFeedback.FindStringSubmatch(f); p != nil {
		return noVerdictText(p[1])
	}
	return noVerdictText(unknownFeedbackHead)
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
	for i := range inc.Status.Conditions {
		if c := &inc.Status.Conditions[i]; c.Type == v1alpha1.TypeChecksUnknown {
			set(&c.Message, cleanMessage(c.Message, c.Status))
		}
	}
	if r := inc.Status.Reanalysis; r != nil && r.Cause == v1alpha1.ReanalysisCauseCheckNoVerdict {
		set(&r.Feedback, cleanFeedback(r.Feedback))
	}
	return changed
}

// scrubSpec does the same for a pending CheckNoVerdict request. A request with another cause, a person's
// above all, is left as it is.
func scrubSpec(inc *v1alpha1.Incident) bool {
	r := inc.Spec.Reanalysis
	if r == nil || r.Cause != v1alpha1.ReanalysisCauseCheckNoVerdict {
		return false
	}
	f := cleanFeedback(r.Feedback)
	if f == r.Feedback {
		return false
	}
	r.Feedback = f
	return true
}
