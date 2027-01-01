package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"
	"github.com/krateo-platformops/provider-runtime/pkg/resource"
)

// AnnotationClosedReason, on an incident the writer (alert-provider) closed, says why. The writer
// sets it in the same object write as spec.closed. ClosedReasonAnalysisFailed: the root-cause
// analysis finally failed and gave no scripts that can run. ClosedReasonAlertRecovered: the Alert
// has been OK for the writer's grace and the incident has no analysis to verify.
const (
	AnnotationClosedReason     = "observability.krateo.io/closed-reason"
	ClosedReasonAnalysisFailed = "analysis-failed"
	ClosedReasonAlertRecovered = "alert-recovered"
)

// AnnotationStaleReanalysis is the controller's record of the reanalysis it requested for an
// ApplyActionStale episode: "<episode>/<count>", where <episode> is the condition's
// lastTransitionTime (RFC 3339, UTC) and <count> is status.reanalysis.count when it asked (0 if
// none). The controller writes it in the same patch as its spec.reanalysis, so a request and its
// record are never apart, and reads only it to decide whether an episode is answered: no time the
// writer stamped is compared with one the controller stamped. Nothing else writes it.
const AnnotationStaleReanalysis = "observability.krateo.io/stale-reanalysis"

// AnnotationStaleReanalyses is how many reanalyses the controller has requested for the incident
// because an applyAction went stale, across all ApplyActionStale episodes: a decimal count. The
// controller writes it in the same patch as each request, and stops requesting at
// StaleReanalysisBudget (condition ReanalysisBudgetExhausted). A person's requests are not counted.
// An incident without it that carries AnnotationStaleReanalysis counts 1: it was asked for once
// before the count existed. A value that does not parse counts as the budget spent. Nothing else
// writes it.
const AnnotationStaleReanalyses = "observability.krateo.io/stale-reanalyses"

// StaleReanalysisBudget is how many reanalyses the controller requests for one incident because an
// applyAction went stale, across all episodes. A person can always request more.
const StaleReanalysisBudget = 3

// AnnotationNoVerdictReanalysis records the analysis the controller last requested a CheckNoVerdict
// reanalysis for: status.reanalysis.count when it asked (0 for the first analysis). A reanalysis
// clears status.lastChecks and moves the count, so the next analysis' first runs decide again;
// within one analysis the controller asks once. It is written in the same patch as the request.
const AnnotationNoVerdictReanalysis = "observability.krateo.io/noverdict-reanalysis"

// AnnotationNoVerdictReanalyses is how many CheckNoVerdict reanalyses the controller has requested
// for the incident: a decimal count, written in the same patch as each request. The controller
// stops at NoVerdictReanalysisBudget; a value that does not parse counts as the budget spent.
const AnnotationNoVerdictReanalyses = "observability.krateo.io/noverdict-reanalyses"

// NoVerdictReanalysisBudget is how many CheckNoVerdict reanalyses the controller requests for one
// incident. Past it, a check without a verdict runs on to ChecksUnknown as before.
const NoVerdictReanalysisBudget = 3

// AnnotationVerifyProbed records the analysis whose verify the controller has run once, read-only,
// before the incident needed it (the first-pass probe): status.reanalysis.count of that analysis.
const AnnotationVerifyProbed = "observability.krateo.io/verify-probed"

// LabelAlert carries the name of the Alert that opened an Incident. Writers set it at creation,
// with the value of spec.alertRef.name, so one alert's incidents list with a label selector in the
// alert's namespace.
const LabelAlert = "observability.krateo.io/alert"

// LabelAnalysis, with the value AnalysisHuman, marks an incident that a person analyzes, not the
// writer's agent. The writer (alert-provider) copies it from the Alert, and drops a reanalysis
// request on such an incident unanswered, so the controller never files one there.
const (
	LabelAnalysis = "observability.krateo.io/analysis"
	AnalysisHuman = "human"
)

// Severity is how serious the incident is. It is the severity of the Alert that opened it.
// +kubebuilder:validation:Enum=Critical;High;Medium;Low
type Severity string

const (
	SeverityCritical Severity = "Critical"
	SeverityHigh     Severity = "High"
	SeverityMedium   Severity = "Medium"
	SeverityLow      Severity = "Low"
)

// State is the lifecycle state of an Incident.
// +kubebuilder:validation:Enum=Analyzing;Open;Verifying;Resolved;Closed
type State string

const (
	// StateAnalyzing: the root-cause analysis runs. No check runs.
	StateAnalyzing State = "Analyzing"
	// StateOpen: the incident holds. The precondition runs every poll interval, until it gives no
	// verdict for too long (condition ChecksUnknown).
	StateOpen State = "Open"
	// StateVerifying: the precondition exited 0, or a human applied the fix. The verify script
	// runs, until it gives no verdict for too long (condition ChecksUnknown).
	StateVerifying State = "Verifying"
	// StateResolved: the verify script exited 0.
	StateResolved State = "Resolved"
	// StateClosed: a human closed the incident, the writer did because its analysis failed, or
	// the controller did because its Alert was deleted.
	StateClosed State = "Closed"
)

// Trigger is what started the investigation.
// +kubebuilder:validation:Enum=alert;composition-condition;user-ask
type Trigger string

const (
	TriggerAlert                Trigger = "alert"
	TriggerCompositionCondition Trigger = "composition-condition"
	TriggerUserAsk              Trigger = "user-ask"
)

// Script names a how-to-fix script whose result status.lastChecks records. Rollback is never
// checked.
// +kubebuilder:validation:Enum=precondition;apply;verify
type Script string

const (
	ScriptPrecondition Script = "precondition"
	ScriptApply        Script = "apply"
	ScriptVerify       Script = "verify"
)

// ResolvedBy is what ended an incident.
// +kubebuilder:validation:Enum=verify;user;alert-gone;analysis-failed;alert-recovered
type ResolvedBy string

const (
	// ResolvedByVerify: the verify script exited 0. Goes with state Resolved.
	ResolvedByVerify ResolvedBy = "verify"
	// ResolvedByUser: a human closed the incident. Goes with state Closed.
	ResolvedByUser ResolvedBy = "user"
	// ResolvedByAlertGone: the Alert in spec.alertRef was deleted, and stayed deleted for the
	// alert-gone grace. Goes with state Closed: nothing proved the problem gone.
	ResolvedByAlertGone ResolvedBy = "alert-gone"
	// ResolvedByAnalysisFailed: the writer closed the incident because its root-cause analysis
	// failed: spec.closed with the closed-reason annotation analysis-failed, both written by the
	// writer (see closedBy in the controller). Goes with state Closed: nothing was checked.
	ResolvedByAnalysisFailed ResolvedBy = "analysis-failed"
	// ResolvedByAlertRecovered: the writer closed the incident because its Alert had been OK for the
	// writer's grace and the incident has no analysis to verify: spec.closed with the closed-reason
	// annotation alert-recovered, both written by the writer (see closedBy in the controller). Goes
	// with state Closed: no script proved the problem gone.
	ResolvedByAlertRecovered ResolvedBy = "alert-recovered"
)

// SourceType is the kind of a piece of evidence.
// +kubebuilder:validation:Enum=logs;events;metrics;object
type SourceType string

const (
	SourceLogs    SourceType = "logs"
	SourceEvents  SourceType = "events"
	SourceMetrics SourceType = "metrics"
	SourceObject  SourceType = "object"
)

// Category is the failure class of a root cause.
// +kubebuilder:validation:Enum=config;capacity;image;network;dependency;permission;other
type Category string

const (
	// CategoryConfig: a wrong value in configuration, e.g. a chart version that does not exist.
	CategoryConfig Category = "config"
	// CategoryCapacity: not enough of a resource: CPU, memory, quota, disk, pods.
	CategoryCapacity Category = "capacity"
	// CategoryImage: an image that cannot be pulled or does not start.
	CategoryImage Category = "image"
	// CategoryNetwork: a connection that fails: DNS, a NetworkPolicy, TLS, an unreachable endpoint.
	CategoryNetwork Category = "network"
	// CategoryDependency: a service the workload depends on is down or wrong.
	CategoryDependency Category = "dependency"
	// CategoryPermission: a request the cluster denied: RBAC (forbidden) or an admission policy.
	CategoryPermission Category = "permission"
	// CategoryOther: none of the above.
	CategoryOther Category = "other"
)

// Owner is who must act on a root cause.
// +kubebuilder:validation:Enum=customer;krateo;unknown
type Owner string

const (
	// OwnerCustomer: the cause is in what the customer controls: the values of their compositions,
	// their own external endpoints.
	OwnerCustomer Owner = "customer"
	// OwnerKrateo: the cause is in what Krateo ships: a chart, a controller, a platform default.
	OwnerKrateo Owner = "krateo"
	// OwnerUnknown: assessed, but the evidence does not decide. It never leads to a ticket proposal.
	OwnerUnknown Owner = "unknown"
)

// OwnerEvidenceKind is what a piece of owner evidence points at.
// +kubebuilder:validation:Enum=component;config;trace;log
type OwnerEvidenceKind string

const (
	// OwnerEvidenceComponent: a shipped component, e.g. the chart or controller that failed.
	OwnerEvidenceComponent OwnerEvidenceKind = "component"
	// OwnerEvidenceConfig: an object holding configuration, e.g. a composition and its values.
	OwnerEvidenceConfig OwnerEvidenceKind = "config"
	// OwnerEvidenceTrace: a trace, by its trace id.
	OwnerEvidenceTrace OwnerEvidenceKind = "trace"
	// OwnerEvidenceLog: a log line, by the object that wrote it.
	OwnerEvidenceLog OwnerEvidenceKind = "log"
)

// TypeReproduced is a condition on the first precondition run with a verdict. True: it exited 1,
// so the script sees the incident. False: it exited 0, so the problem was gone by the first check;
// the incident moves to Verifying and verify decides. It is a record only: neither status stops a
// script. Absent until the first verdict.
const TypeReproduced prv1.ConditionType = "Reproduced"

// Reasons of the Reproduced condition.
const (
	ReasonPreconditionHolds  prv1.ConditionReason = "PreconditionHolds"
	ReasonPreconditionPassed prv1.ConditionReason = "PreconditionPassed"
)

// TypeChecksUnknown is a condition on the current script. True: it gave no verdict (no exit 0 or
// 1) in too many consecutive runs, or for too long, so it no longer runs; the message carries the
// last exit code. Only spec.applied, spec.closed, spec.reanalysis or an apply run that
// exits 0 moves such an incident. False: the script it named is no longer current. Absent while
// no script has hit the bound.
const TypeChecksUnknown prv1.ConditionType = "ChecksUnknown"

// Reasons of the ChecksUnknown condition.
const (
	// ReasonPreconditionNoVerdict: True, the precondition hit the bound while Open.
	ReasonPreconditionNoVerdict prv1.ConditionReason = "PreconditionNoVerdict"
	// ReasonVerifyNoVerdict: True, verify hit the bound while Verifying.
	ReasonVerifyNoVerdict prv1.ConditionReason = "VerifyNoVerdict"
	// ReasonChecksResumed: False, the script that hit the bound is no longer current: the state
	// changed, or a reanalysis replaced the scripts.
	ReasonChecksResumed prv1.ConditionReason = "ChecksResumed"
)

// TypeAlertGone is a condition on the Alert in spec.alertRef, read while the incident is Open or
// Verifying. True: the API server answered NotFound for it. Once True for the alert-gone grace,
// the controller closes the incident with resolution.by alert-gone. False: the Alert exists again.
// Absent while the Alert has always been found.
const TypeAlertGone prv1.ConditionType = "AlertGone"

// Reasons of the AlertGone condition.
const (
	ReasonAlertNotFound prv1.ConditionReason = "AlertNotFound"
	ReasonAlertFound    prv1.ConditionReason = "AlertFound"
)

// TypeApplyActionStale is a condition on status.howToFix.applyAction, read from API discovery
// while the incident is Open or Verifying: whether this cluster serves the apiVersion and
// resource it targets. True: it does not, so the portal's Apply would fail; the message is
// "applyAction targets <apiVersion> <resource>, which this cluster does not serve; served:
// <versions>", with the versions that serve the resource sorted and comma-separated, or "none".
// The controller re-targets applyAction itself, with no reanalysis, only when the change is
// provably version-only: the resource is a CRD whose storage version is served; every field the
// payload sets is declared, with a matching type, in that version's schema (a field kept only by
// x-kubernetes-preserve-unknown-fields is not declared); and no script of howToFix names the old
// version. It then rewrites applyAction.apiVersion (and, for create, the payload's apiVersion) to
// the storage version, and the condition is False with reason Retargeted. Nothing was approved in
// advance: a person reviews and applies the re-targeted action as any other. Otherwise the
// condition is True and the controller requests a reanalysis, within StaleReanalysisBudget. False:
// the target is served. Absent while there is no applyAction. A failed discovery or CRD read
// changes nothing.
const TypeApplyActionStale prv1.ConditionType = "ApplyActionStale"

// Reasons of the ApplyActionStale condition.
const (
	// ReasonVersionNotServed: True, the resource is served, at other versions only.
	ReasonVersionNotServed prv1.ConditionReason = "VersionNotServed"
	// ReasonResourceNotFound: True, the resource is served at no version.
	ReasonResourceNotFound prv1.ConditionReason = "ResourceNotFound"
	// ReasonServed: False, the target is served.
	ReasonServed prv1.ConditionReason = "Served"
	// ReasonRetargeted: False, the controller re-targeted applyAction from a version no longer
	// served to the CRD's storage version. The message is "applyAction re-targeted from <old> to
	// <new> <resource>: <old> is not served, and every field it sets is declared in <new>; review
	// and apply it again". It stays while the re-targeted version is served.
	ReasonRetargeted prv1.ConditionReason = "Retargeted"
)

// TypeScriptsRefused is True while the controller refuses to run an incident's scripts because
// they are in the wrong field for its namespace: a tenant incident with scripts in
// status.howToFix, or a platform incident with scripts in spec.confinedHowToFix. The message says
// which. No script of the incident runs, no pod is created. False once the scripts are in the
// right field or gone; absent on an incident that never had the problem.
const TypeScriptsRefused prv1.ConditionType = "ScriptsRefused"

// Reasons of ScriptsRefused.
const (
	ReasonTenantScriptsNotConfined prv1.ConditionReason = "TenantScriptsNotConfined"
	ReasonPlatformScriptsConfined  prv1.ConditionReason = "PlatformScriptsConfined"
	ReasonScriptsAccepted          prv1.ConditionReason = "ScriptsAccepted"
	// ReasonAdmissionPolicyMissing: the ValidatingAdmissionPolicy (or its binding) that confines the
	// controller's RoleBindings does not exist or does not deny. Tenant incidents with confined
	// scripts run nothing until it does.
	ReasonAdmissionPolicyMissing prv1.ConditionReason = "AdmissionPolicyMissing"
	// ReasonAdmissionPolicyDrifted: the policy or binding exists but is not the one the chart
	// rendered (it was edited). Tenant runs wait for it to be put back.
	ReasonAdmissionPolicyDrifted prv1.ConditionReason = "AdmissionPolicyDrifted"
)

// TypeReanalysisBudgetExhausted is a condition on the controller's reanalysis requests for stale
// applyActions. True: ApplyActionStale is True, this episode has no request, and the controller has
// already requested StaleReanalysisBudget for the incident, so it requests none: a person must
// re-run the analysis. Absent otherwise. Read while the incident is Open or Verifying.
const TypeReanalysisBudgetExhausted prv1.ConditionType = "ReanalysisBudgetExhausted"

// ReasonBudgetSpent is the reason of a True ReanalysisBudgetExhausted.
const ReasonBudgetSpent prv1.ConditionReason = "BudgetSpent"

// AlertRef locates the Alert that opened an Incident.
type AlertRef struct {
	// Name of the Alert. It is also the value of the observability.krateo.io/alert label, so it is
	// at most 63 characters.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	Name string `json:"name"`

	// Namespace of the Alert. Writers create the Incident in this namespace.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	Namespace string `json:"namespace"`
}

// IncidentSpec is what opened the incident and what humans decided about it.
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.closed) || !oldSelf.closed || (has(self.closed) && self.closed)",message="closed cannot be unset"
type IncidentSpec struct {
	// AlertRef is the Alert that opened the incident. It is immutable.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="alertRef is immutable"
	AlertRef AlertRef `json:"alertRef"`

	// Trigger is what started the investigation.
	// +optional
	Trigger Trigger `json:"trigger,omitempty"`

	// Prompt is the root-cause-analysis prompt sent to incident-agent.
	// +optional
	Prompt string `json:"prompt,omitempty"`

	// TriggeredAt is when the firing that opened the incident arrived.
	// +optional
	TriggeredAt *metav1.Time `json:"triggeredAt,omitempty"`

	// Applied says a human ran the apply script: in a terminal followed by "I applied it", or with
	// the portal's Apply. The controller consumes it: it moves an Open incident to Verifying,
	// records an apply result and sets applied back to false.
	// +optional
	Applied bool `json:"applied,omitempty"`

	// Closed says a human closed the incident, or the writer did because its analysis failed (with
	// the closed-reason annotation). It moves any state to Closed and cannot be unset.
	// +optional
	Closed bool `json:"closed,omitempty"`

	// Reanalysis asks for a new root-cause analysis of an Open or Verifying incident. The writer
	// (alert-provider) consumes it: it records it in status.reanalysis, moves the incident back to
	// Analyzing, removes this field and runs the analysis again. In any other state it is removed
	// unanswered. A person sets it (the portal's re-run), or the controller does, with cause
	// ApplyActionStale, when the cluster stops serving the target of status.howToFix.applyAction
	// and a re-target is not provably safe, at most StaleReanalysisBudget times per incident.
	// +optional
	Reanalysis *ReanalysisRequest `json:"reanalysis,omitempty"`

	// ConfinedHowToFix is the fix of an incident in a tenant namespace (one not in the chart's
	// checks.platformNamespaces), in the same shape as status.howToFix. The controller runs its
	// precondition and verify under a service account that can read only the incident's own
	// namespace, and its apply for a human with the human's own credentials. The writer puts a
	// tenant incident's scripts here and nowhere else: a tenant incident whose status.howToFix
	// carries a script is refused (condition ScriptsRefused) and runs nothing. An incident in a
	// platform namespace that carries scripts here is refused too: nothing confines them there.
	// +optional
	ConfinedHowToFix *HowToFix `json:"confinedHowToFix,omitempty"`
}

// ReanalysisCause is who, or what, asked for a reanalysis.
// +kubebuilder:validation:Enum=Person;ApplyActionStale;CheckNoVerdict
type ReanalysisCause string

const (
	// ReanalysisCausePerson: a person asked, from the portal or by writing spec.reanalysis. The
	// default: a request without a cause is a person's.
	ReanalysisCausePerson ReanalysisCause = "Person"
	// ReanalysisCauseApplyActionStale: the controller asked, because ApplyActionStale became True:
	// the cluster does not serve the target of status.howToFix.applyAction, and the controller
	// could not prove a re-target safe. It asks once per episode of the condition, and at most
	// StaleReanalysisBudget times per incident.
	ReanalysisCauseApplyActionStale ReanalysisCause = "ApplyActionStale"
	// ReanalysisCauseCheckNoVerdict: the controller asked, because a check's first run in the
	// current analysis exited with a code other than 0 or 1: the script can never give a verdict.
	// The feedback carries the script and its exit code, never what it printed. Once per analysis, at most
	// NoVerdictReanalysisBudget times per incident.
	ReanalysisCauseCheckNoVerdict ReanalysisCause = "CheckNoVerdict"
)

// ReanalysisFeedbackApplyActionStale is the feedback of the controller's request.
const ReanalysisFeedbackApplyActionStale = "applyAction targets a version this cluster no longer serves"

// ReanalysisRequest is a request for a new root-cause analysis.
type ReanalysisRequest struct {
	// Cause is who asked: Person (the default), or the controller: ApplyActionStale or
	// CheckNoVerdict.
	// +kubebuilder:default=Person
	// +optional
	Cause ReanalysisCause `json:"cause,omitempty"`

	// Feedback is what the person asking found wrong with the analysis, for the agent to address.
	// +kubebuilder:validation:MaxLength=2000
	// +optional
	Feedback string `json:"feedback,omitempty"`
}

// Reanalysis records the latest consumed spec.reanalysis: the request the current analysis
// answers.
type Reanalysis struct {
	// At is when the request was consumed.
	At metav1.Time `json:"at"`

	// Cause is the request's cause; the writer copies it from spec.reanalysis.cause.
	// +kubebuilder:default=Person
	// +optional
	Cause ReanalysisCause `json:"cause,omitempty"`

	// Feedback is the request's feedback.
	// +kubebuilder:validation:MaxLength=2000
	// +optional
	Feedback string `json:"feedback,omitempty"`

	// Count is how many reanalyses the incident has had.
	// +kubebuilder:validation:Minimum=1
	Count int32 `json:"count"`
}

// HowToFix is the fix as bash scripts, written by the root-cause analysis. The controller runs
// precondition and verify in a read-only sandbox; a human runs apply, and rollback to undo it. For
// precondition and verify, exit 0 means the incident is gone and exit 1 that it holds; any other
// exit, or a timeout, is unknown and changes no state. A script that stays unknown too long stops
// (condition ChecksUnknown).
type HowToFix struct {
	// Precondition tests whether the incident still holds. It tests the root-cause object, never
	// the alert's rows.
	// +optional
	Precondition string `json:"precondition,omitempty"`

	// Apply is the fix. A human reviews and runs it.
	// +optional
	Apply string `json:"apply,omitempty"`

	// Verify tests whether the fix worked.
	// +optional
	Verify string `json:"verify,omitempty"`

	// Rollback undoes apply: it restores what apply changed. A human runs it to revert an applied
	// fix. The controller never runs it, and running it moves no state.
	// +optional
	Rollback string `json:"rollback,omitempty"`

	// ApplyAction is apply as one Kubernetes API write, when it is one. The portal's Apply sends it
	// as the clicking user, then sets spec.applied. The controller never sends it.
	// +optional
	ApplyAction *ApplyAction `json:"applyAction,omitempty"`
}

// ApplyAction is one Kubernetes API write: the object at apiVersion, resource, namespace and name,
// and what to send it.
type ApplyAction struct {
	// Verb is patch (payload is a JSON merge patch), create (payload is the object) or delete.
	// +kubebuilder:validation:Enum=patch;create;delete
	Verb string `json:"verb"`

	// APIVersion is the target's v1 or <group>/<version>.
	APIVersion string `json:"apiVersion"`

	// Resource is the target's lowercase plural resource name.
	Resource string `json:"resource"`

	// Namespace is the target's namespace; empty for a cluster-scoped object.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Name is the target's name; for create, the new object's.
	Name string `json:"name"`

	// Payload is the body: the merge patch, or the object to create. A delete has none.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:validation:Type=object
	// +optional
	Payload *runtime.RawExtension `json:"payload,omitempty"`
}

// LastCheck is the latest result of a script.
type LastCheck struct {
	// Exit is the script's exit code. It is absent when the run produced none (a timeout, a pod
	// that never ran) and on the apply result that records a consumed spec.applied.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=255
	// +optional
	Exit *int32 `json:"exit,omitempty"`

	// Since is when the script started giving this result. A precondition or verify run that gives
	// the same result again leaves it unchanged; every apply run sets it.
	Since metav1.Time `json:"since"`

	// Output never holds what the run printed: that is not stored. For an unknown precondition or
	// verify result it says so, after the controller's own reason where there is no exit code. It is
	// set only for unknown results, from the run that started giving the result.
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Output string `json:"output,omitempty"`

	// NoVerdict is the streak of consecutive precondition or verify runs without a verdict that
	// ends at this result, whatever their exit codes. It is set only for unknown results; a
	// verdict, 0 or 1, ends the streak.
	// +optional
	NoVerdict *NoVerdict `json:"noVerdict,omitempty"`
}

// NoVerdict is a streak of consecutive runs of one script that gave no exit 0 or 1.
type NoVerdict struct {
	// Runs is how many runs the streak has.
	// +kubebuilder:validation:Minimum=1
	Runs int32 `json:"runs"`

	// Since is when the first run of the streak ended.
	Since metav1.Time `json:"since"`

	// Last is when the latest run of the streak ended. A run that ended no later is not counted
	// again.
	Last metav1.Time `json:"last"`
}

// LastChecks holds the latest result of each script.
type LastChecks struct {
	// +optional
	Precondition *LastCheck `json:"precondition,omitempty"`

	// +optional
	Apply *LastCheck `json:"apply,omitempty"`

	// +optional
	Verify *LastCheck `json:"verify,omitempty"`
}

// Resolution records how an incident ended.
type Resolution struct {
	// By is what ended it: verify (state Resolved), or user, alert-gone, analysis-failed or
	// alert-recovered (state Closed).
	By ResolvedBy `json:"by"`

	// At is when it ended.
	At metav1.Time `json:"at"`
}

// RootCause is the conclusion of the root-cause analysis.
type RootCause struct {
	// Statement is the root cause.
	// +optional
	Statement string `json:"statement,omitempty"`

	// Confidence is a decimal string in [0, 1], e.g. "0.85".
	// +optional
	Confidence string `json:"confidence,omitempty"`

	// Category is the failure class: config, capacity, image, network, dependency, permission (an
	// RBAC or admission denial) or other.
	// +optional
	Category Category `json:"category,omitempty"`

	// Owner is who must act on the root cause: customer or krateo, or unknown when the evidence
	// does not decide. Absent: the owner was not assessed. Writers derive it from ownerEvidence: a
	// chart or controller Krateo ships points to krateo; the values of a customer's composition, or
	// the customer's own external endpoint, point to customer. unknown never leads to a ticket
	// proposal. The controller does not read it: it changes neither the state nor resolution.by.
	// +optional
	Owner Owner `json:"owner,omitempty"`

	// OwnerEvidence is what the owner rests on, at most 8 pieces.
	// +kubebuilder:validation:MaxItems=8
	// +optional
	OwnerEvidence []OwnerEvidence `json:"ownerEvidence,omitempty"`
}

// OwnerEvidence is one piece of evidence for RootCause.Owner.
type OwnerEvidence struct {
	// Kind is what Ref points at: component (a chart or controller; one Krateo ships points to
	// krateo), config (an object holding configuration; a customer composition's values point to
	// customer), trace (a trace id) or log (the object that wrote the log line).
	Kind OwnerEvidenceKind `json:"kind"`

	// Ref is an object reference, group/Kind/namespace/name (namespace empty for a cluster-scoped
	// object, group empty for the core group), or for kind trace a trace id.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	Ref string `json:"ref"`

	// Note says, in a sentence, why this evidence points to the owner, e.g. "chart shipped by
	// Krateo" or "endpoint is the customer's own API".
	// +kubebuilder:validation:MaxLength=300
	// +optional
	Note string `json:"note,omitempty"`
}

// Source is one piece of evidence the analysis rests on.
type Source struct {
	// Type is the kind of evidence.
	// +optional
	Type SourceType `json:"type,omitempty"`

	// Ref is where the evidence came from: a query, an object reference, a metric name.
	// +optional
	Ref string `json:"ref,omitempty"`

	// Excerpt is the relevant part of the evidence, verbatim.
	// +optional
	Excerpt string `json:"excerpt,omitempty"`
}

// ReasoningStep is one step of the reasoning trace.
type ReasoningStep struct {
	// Step is the 1-based position of this step.
	// +optional
	Step int32 `json:"step,omitempty"`

	// Statement is what this step concludes.
	// +optional
	Statement string `json:"statement,omitempty"`

	// EvidenceRefs are the 0-based indices into status.sources that back this step.
	// +optional
	EvidenceRefs []int32 `json:"evidenceRefs,omitempty"`
}

// AnalyzedResource is a cluster object the analysis read.
type AnalyzedResource struct {
	// GVR is the object's group/version/resource, e.g. apps/v1/deployments.
	// +optional
	GVR string `json:"gvr,omitempty"`

	// +optional
	Name string `json:"name,omitempty"`

	// +optional
	Namespace string `json:"namespace,omitempty"`

	// WhatWasRead is what of the object the analysis inspected: status, events, spec, ...
	// +optional
	WhatWasRead string `json:"whatWasRead,omitempty"`
}

// IncidentStatus is the incident's lifecycle, its checks and its root-cause analysis.
// +kubebuilder:validation:XValidation:rule="has(self.resolution) == (has(self.state) && self.state in ['Resolved', 'Closed'])",message="resolution is set exactly when state is Resolved or Closed"
// +kubebuilder:validation:XValidation:rule="!has(self.resolution) || (has(self.state) && ((self.resolution.by == 'verify') == (self.state == 'Resolved')))",message="Resolved goes with resolution.by verify, Closed with resolution.by user, alert-gone, analysis-failed or alert-recovered"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.state) || !(oldSelf.state in ['Resolved', 'Closed']) || (has(self.state) && (self.state == oldSelf.state || self.state == 'Closed'))",message="Resolved can only become Closed, and Closed is final"
type IncidentStatus struct {
	prv1.ConditionedStatus `json:",inline"`

	// State is the lifecycle state. Writers set Analyzing in the first status write.
	// +optional
	State State `json:"state,omitempty"`

	// Severity is the severity of the Alert that opened the incident, copied from its
	// spec.severity once, when the writer opens the incident. It has no default, and the controller
	// never changes it.
	// +optional
	Severity Severity `json:"severity,omitempty"`

	// HowToFix is the fix the root-cause analysis wrote.
	// +optional
	HowToFix *HowToFix `json:"howToFix,omitempty"`

	// LastChecks is the latest result of each script. It changes only when a result does, so a
	// check that keeps giving the same verdict writes nothing; each unknown run is counted in its
	// noVerdict streak, up to the bound that stops the script.
	// +optional
	LastChecks *LastChecks `json:"lastChecks,omitempty"`

	// VerifyingSince is when the incident last entered Verifying, or was applied again while
	// Verifying: the start of the settle window. It is set only while Verifying.
	// +optional
	VerifyingSince *metav1.Time `json:"verifyingSince,omitempty"`

	// Resolution records how the incident ended. It is set exactly when state is Resolved or Closed.
	// +optional
	Resolution *Resolution `json:"resolution,omitempty"`

	// Report is the root-cause analysis in markdown.
	// +optional
	Report string `json:"report,omitempty"`

	// RootCause is the analysis' conclusion.
	// +optional
	RootCause *RootCause `json:"rootCause,omitempty"`

	// Sources is the evidence the analysis rests on. reasoningTrace steps cite it by 0-based index.
	// +optional
	Sources []Source `json:"sources,omitempty"`

	// ReasoningTrace is the ordered reasoning, each step citing its sources.
	// +optional
	ReasoningTrace []ReasoningStep `json:"reasoningTrace,omitempty"`

	// AnalyzedResources are the cluster objects the analysis read.
	// +optional
	AnalyzedResources []AnalyzedResource `json:"analyzedResources,omitempty"`

	// MissingContext is what the analysis could not see but needed.
	// +optional
	MissingContext []string `json:"missingContext,omitempty"`

	// Assumptions are what the analysis assumed for lack of context.
	// +optional
	Assumptions []string `json:"assumptions,omitempty"`

	// Error is why the root-cause analysis failed.
	// +optional
	Error string `json:"error,omitempty"`

	// CompletedAt is when the root-cause analysis finished.
	// +optional
	CompletedAt *metav1.Time `json:"completedAt,omitempty"`

	// Reanalysis is the latest spec.reanalysis the writer consumed.
	// +optional
	Reanalysis *Reanalysis `json:"reanalysis,omitempty"`
}

// +kubebuilder:object:root=true

// An Incident is one occurrence of an alert's problem, from its root-cause analysis to its end. An
// Alert has any number of Incidents: while it fires, a firing an open Incident describes opens
// nothing, and a firing none describes opens a new one. Its own checks resolve it, or a
// human closes it; the Alert returning to OK does neither.
// +kubebuilder:printcolumn:name="Alert",type="string",JSONPath=".spec.alertRef.name"
// +kubebuilder:printcolumn:name="State",type="string",JSONPath=".status.state"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:selectablefield:JSONPath=".status.state"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced,shortName=inc,categories={krateo,observability}
// +kubebuilder:metadata:annotations="helm.sh/resource-policy=keep"
type Incident struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   IncidentSpec   `json:"spec"`
	Status IncidentStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// IncidentList contains a list of Incident.
type IncidentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Incident `json:"items"`
}

var (
	_ resource.Managed     = &Incident{}
	_ resource.ManagedList = &IncidentList{}
)

// GetCondition of this Incident.
func (mg *Incident) GetCondition(ct prv1.ConditionType) prv1.Condition {
	return mg.Status.GetCondition(ct)
}

// SetConditions of this Incident.
func (mg *Incident) SetConditions(c ...prv1.Condition) {
	mg.Status.SetConditions(c...)
}

// GetItems of this IncidentList.
func (l *IncidentList) GetItems() []resource.Managed {
	items := make([]resource.Managed, len(l.Items))
	for i := range l.Items {
		items[i] = &l.Items[i]
	}
	return items
}
