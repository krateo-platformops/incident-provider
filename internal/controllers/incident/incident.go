// Package incident is the controller of Incident managed resources. An Incident has no external
// resource: Observe always finds it, and decides from the Incident whether its current step, the
// precondition while Open or verify while Verifying, has a result to record or a run to start.
// Check pods only carry the runs. Observe also reads, once a poll interval, whether the Alert that
// opened an Open or Verifying incident still exists.
package incident

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/krateo-platformops/plumbing/kubeutil/event"
	"github.com/krateo-platformops/plumbing/kubeutil/eventrecorder"
	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"
	"github.com/krateo-platformops/provider-runtime/pkg/meta"
	"github.com/krateo-platformops/provider-runtime/pkg/ratelimiter"
	"github.com/krateo-platformops/provider-runtime/pkg/reconciler"
	"github.com/krateo-platformops/provider-runtime/pkg/resource"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
	"github.com/krateo-platformops/incident-provider/internal/controllers/common/option"
)

var errNotIncident = errors.New("managed resource is not an Incident")

const actionReconcile event.Action = "Reconcile"

// AlertGroupVersionKind is the Alert an Incident's spec.alertRef names. alert-provider serves it.
var AlertGroupVersionKind = schema.GroupVersionKind{Group: "observability.krateo.io", Version: "v1alpha1", Kind: "Alert"}

// Options configure the Incident controller.
type Options struct {
	Controller option.ControllerOptions
	// Checks is the check cadence; its PollInterval is taken from Controller.
	Checks Config
	Pods   CheckPods
	// TenantRole is the ClusterRole bound, by RoleBinding, to each tenant namespace's check
	// service account. Empty: tenant incidents cannot run their checks.
	TenantRole string
	// TenantPolicy names the ValidatingAdmissionPolicy and binding that confine the controller's
	// RoleBinding writes; tenant checks run only while both exist.
	TenantPolicy string
	// TenantPolicyHash and TenantBindingHash are the fingerprints of the policy and binding the chart
	// rendered; the live ones must match.
	TenantPolicyHash, TenantBindingHash string
	// ClosedReasonPolicy names the ValidatingAdmissionPolicy and binding that let only the configured
	// writers touch the closed-reason annotation; ClosedReasonPolicyHash and ClosedReasonBindingHash
	// are the fingerprints the chart rendered (empty without writers). The annotation is believed
	// only while the live ones match.
	ClosedReasonPolicy, ClosedReasonPolicyHash, ClosedReasonBindingHash string
	// SweepInterval is how often the identities of tenant namespaces that no longer need one are
	// deleted.
	SweepInterval time.Duration
	// Discovery reads whether the cluster serves the target of an applyAction. Nil: a discovery
	// client of the manager's config. It is never cached: the manager's RESTMapper only learns
	// new versions, and keeps answering for a version the cluster stopped serving.
	Discovery discovery.DiscoveryInterface
	// CRDs reads a CustomResourceDefinition by name, to decide whether a stale applyAction can be
	// re-targeted. Nil: an apiextensions client of the manager's config, never cached.
	CRDs func(ctx context.Context, name string) (*apiextensionsv1.CustomResourceDefinition, error)
}

// Setup adds the Incident controller to the manager.
func Setup(mgr ctrl.Manager, o Options) error {
	name := reconciler.ControllerName(v1alpha1.IncidentGroupKind)
	log := o.Controller.Logger.WithValues("controller", name)

	recorder, err := eventrecorder.Create(context.Background(), mgr.GetConfig(), name, nil)
	if err != nil {
		return fmt.Errorf("failed to create event recorder: %w", err)
	}
	rec := event.NewAPIRecorder(recorder)

	cfg := o.Checks
	cfg.PollInterval = o.Controller.PollInterval
	pods := o.Pods
	pods.Tenancy = cfg.Tenancy
	runs := newLastRuns()

	disc := o.Discovery
	if disc == nil {
		d, err := discovery.NewDiscoveryClientForConfigAndClient(mgr.GetConfig(), mgr.GetHTTPClient())
		if err != nil {
			return fmt.Errorf("failed to create discovery client: %w", err)
		}
		disc = d
	}
	crds := crdGetter(o.CRDs)
	if crds == nil {
		cs, err := apiextensionsclient.NewForConfigAndClient(mgr.GetConfig(), mgr.GetHTTPClient())
		if err != nil {
			return fmt.Errorf("failed to create apiextensions client: %w", err)
		}
		crds = func(ctx context.Context, name string) (*apiextensionsv1.CustomResourceDefinition, error) {
			return cs.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
		}
	}

	identity := NewIdentity(mgr.GetClient(), mgr.GetAPIReader(), pods.Namespace, cfg.Tenancy).WithRole(o.TenantRole).WithPolicy(o.TenantPolicy).WithPolicyHashes(o.TenantPolicyHash, o.TenantBindingHash)
	if o.SweepInterval > 0 {
		if err := SetupSweeper(mgr, NewSweeper(identity, o.SweepInterval, log)); err != nil {
			return fmt.Errorf("failed to set up the tenant identity sweeper: %w", err)
		}
	}

	settle := newSettleWindow()
	r := newReconciler(mgr, &connector{kube: mgr.GetClient(), alerts: mgr.GetAPIReader(), cfg: cfg, pods: pods, identity: identity,
		closedReason: NewClosedReasonGuard(mgr.GetAPIReader(), o.ClosedReasonPolicy, o.ClosedReasonPolicyHash, o.ClosedReasonBindingHash),
		closedSettle: settle,
		runs:         runs, alertReads: newLastRuns(), discovery: disc, targetReads: newTargetReads(), crds: crds, reader: mgr.GetAPIReader(),
		log: log, rec: rec, started: sync.OnceValue(time.Now)}, cfg, runs, settle, log, rec, o.Controller.Timeout)

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		WithOptions(o.Controller.ForControllerRuntime()).
		For(&v1alpha1.Incident{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(incidentOfPod)).
		Complete(ratelimiter.New(name, r, o.Controller.GlobalRateLimiter))
}

// newReconciler builds the Incident reconciler. Alerts are read past the cache, one at a time: no
// informer on every Alert, and a missing Alert CRD is one failed read, not a cache that never
// syncs. The live API reader is for a status-write conflict only: its error then carries the live
// resourceVersion and generation, the status keys that differ and the newest managedFields entry,
// which says who wrote last. Nothing is decided from that read.
func newReconciler(mgr ctrl.Manager, conn reconciler.ExternalConnecter, cfg Config, runs *lastRuns, settle *settleWindow, log logging.Logger, rec event.Recorder, timeout time.Duration) *reconciler.Reconciler {
	return reconciler.NewReconciler(mgr,
		resource.ManagedKind(v1alpha1.IncidentGroupVersionKind),
		reconciler.WithExternalConnecter(conn),
		reconciler.WithPollInterval(cfg.PollInterval),
		reconciler.WithPollIntervalHook(settleHook(func(mg resource.Managed, poll time.Duration) time.Duration {
			return runs.pollIntervalHook(cfg.Tenancy, mg, poll)
		}, settle, time.Now)),
		reconciler.WithLogger(log),
		reconciler.WithRecorder(rec),
		reconciler.WithTimeout(timeout),
		reconciler.WithAPIReader(mgr.GetAPIReader()),
	)
}

// incidentOfPod maps a check pod to its Incident, so a finished check is read at once.
func incidentOfPod(_ context.Context, o client.Object) []reconcile.Request {
	a := o.GetAnnotations()
	ns, name := a[annotationIncidentNamespace], a[annotationIncidentName]
	if ns == "" || name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}}
}

// lastRuns is when each incident's last check ended. It is held in memory only: a check that
// gives the same result writes nothing, so the status does not say when the last one ran. After a
// restart every incident's check is due at once.
type lastRuns struct {
	mu sync.Mutex
	at map[types.UID]time.Time
}

func newLastRuns() *lastRuns {
	return &lastRuns{at: map[types.UID]time.Time{}}
}

func (l *lastRuns) get(uid types.UID) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at[uid]
}

// seen records a run of uid that ended at at, unless a later one is known.
func (l *lastRuns) seen(uid types.UID, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if at.After(l.at[uid]) {
		l.at[uid] = at
	}
}

func (l *lastRuns) forget(uid types.UID) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.at, uid)
}

// pollIntervalHook requeues an incident when its next check falls due, within the poll interval.
func (l *lastRuns) pollIntervalHook(t Tenancy, mg resource.Managed, poll time.Duration) time.Duration {
	inc, ok := mg.(*v1alpha1.Incident)
	if !ok || currentScript(t, inc) == "" {
		return poll
	}
	d := time.Until(nextCheckAt(inc, l.get(inc.UID), poll))
	switch {
	case d <= 0:
		// A check is running or starting; its pod's events requeue the incident.
		return poll
	case d < time.Second:
		return time.Second
	case d > poll:
		return poll
	}
	return d
}

type connector struct {
	kube   client.Client
	alerts client.Reader
	cfg    Config
	pods   CheckPods
	// identity makes the service account and RoleBinding of each tenant namespace.
	identity *Identity
	// closedReason says whether the closed-reason annotation may be believed.
	closedReason *ClosedReasonGuard
	closedSettle *settleWindow
	runs         *lastRuns
	// alertReads is when each incident's Alert was last read.
	alertReads *lastRuns
	// discovery and targetReads read whether the cluster serves each applyAction's target.
	discovery   discovery.DiscoveryInterface
	targetReads *targetReads
	// crds reads the CRD of a stale applyAction's target, to decide whether it can be re-targeted.
	crds crdGetter
	// reader reads an incident past the cache, to recheck a reanalysis request after a conflict.
	reader client.Reader
	log    logging.Logger
	rec    event.Recorder
	// started is when this controller first looked at an incident: after it became the leader, not before.
	started func() time.Time
}

func (c *connector) Connect(_ context.Context, mg resource.Managed) (reconciler.ExternalClient, error) {
	inc, ok := mg.(*v1alpha1.Incident)
	if !ok {
		return nil, errNotIncident
	}
	return &external{
		kube:         c.kube,
		alerts:       c.alerts,
		cfg:          c.cfg,
		pods:         c.pods,
		identity:     c.identity,
		closedReason: c.closedReason,
		closedSettle: c.closedSettle,
		runs:         c.runs,
		alertReads:   c.alertReads,
		discovery:    c.discovery,
		targetReads:  c.targetReads,
		crds:         c.crds,
		reader:       c.reader,
		log:          c.log.WithValues("incident", inc.Namespace+"/"+inc.Name),
		rec:          c.rec,
		now:          time.Now,
		started:      c.started(),
	}, nil
}

// plan is what Observe found for Update to act on. A new external serves each reconcile.
type plan struct {
	// changes are the state changes to announce once the status is persisted.
	changes []change
	// dirty means the status changed beyond conditions.
	dirty bool
	// due means the current script has no running check and its next run is due.
	due bool
	// from is when the wait for the due run started; it names the run's pod.
	from time.Time
	// consumeApplied means spec.applied was acted on and goes back to false.
	consumeApplied bool
	// requestReanalysis means ApplyActionStale is True and its episode has no reanalysis yet: the
	// controller sets spec.reanalysis.
	requestReanalysis bool
	// stale are the check pods to delete: finished ones, and those of a script no longer current.
	stale []corev1.Pod
	// live is the running check pod of the current script.
	live *corev1.Pod
	// noVerdict is a check's first run in this analysis that exited with neither 0 nor 1: the
	// controller asks for a CheckNoVerdict reanalysis when noVerdictReanalysisDue (see noverdict.go).
	noVerdict *firstNoVerdict
	// probe means the verify probe is due; probing means one is running; probed is the analysis a
	// finished probe ran for, to record (AnnotationVerifyProbed).
	probe, probing bool
	probed         string
	// scrubSpec means spec.reanalysis still holds text of a check run from an earlier version.
	scrubSpec bool
}

func (p plan) String() string {
	var parts []string
	for _, c := range p.changes {
		parts = append(parts, c.message)
	}
	if p.consumeApplied {
		parts = append(parts, "spec.applied consumed")
	}
	if p.scrubSpec {
		parts = append(parts, "check output to remove from spec.reanalysis")
	}
	if p.requestReanalysis {
		parts = append(parts, "reanalysis to request")
	}
	if p.noVerdict != nil {
		parts = append(parts, string(p.noVerdict.script)+" gave no verdict on its first run")
	}
	if p.probe {
		parts = append(parts, "verify probe due")
	}
	if p.probed != "" {
		parts = append(parts, "verify probe finished")
	}
	if n := len(p.stale); n > 0 {
		parts = append(parts, fmt.Sprintf("%d check pod(s) to delete", n))
	}
	if p.due {
		parts = append(parts, "check due")
	}
	return strings.Join(parts, "; ")
}

type external struct {
	kube         client.Client
	alerts       client.Reader
	cfg          Config
	pods         CheckPods
	identity     *Identity
	closedReason *ClosedReasonGuard
	closedSettle *settleWindow
	runs         *lastRuns
	alertReads   *lastRuns
	discovery    discovery.DiscoveryInterface
	targetReads  *targetReads
	crds         crdGetter
	reader       client.Reader
	log          logging.Logger
	rec          event.Recorder
	now          func() time.Time
	started      time.Time
	plan         plan
}

// Observe reads the incident's check pods, records the finished ones and applies the resulting
// transitions and the human decisions in spec to the status. It changes nothing outside the
// Incident object held in memory; Update persists and acts. The Incident always exists: a status
// to persist, a check pod to delete or a check that is due make it out of date.
func (e *external) Observe(ctx context.Context, mg resource.Managed) (reconciler.ExternalObservation, error) {
	inc, ok := mg.(*v1alpha1.Incident)
	if !ok {
		return reconciler.ExternalObservation{}, errNotIncident
	}

	pods, cms, err := e.list(ctx, inc)
	if err != nil {
		return reconciler.ExternalObservation{}, err
	}
	if meta.WasDeleted(inc) {
		e.closedSettle.forget(inc.UID)
		e.runs.forget(inc.UID)
		e.alertReads.forget(inc.UID)
		if e.targetReads != nil {
			e.targetReads.forget(inc.UID)
		}
		// A deleted Incident is Deleting. provider-runtime sets that itself while it deletes, after
		// a successful Observe and after a failed one (v1.8.2), so this write is not required;
		// it keeps every successful Observe answering Ready.
		inc.SetConditions(prv1.Deleting())
		return reconciler.ExternalObservation{ResourceExists: len(pods)+len(cms) > 0}, nil
	}

	now := e.now()
	before := inc.Status.DeepCopy()
	scrubStatus(inc)
	// Asked of a copy: the object itself is changed in Update, after the status is persisted.
	staleSpec := scrubSpec(inc.DeepCopy())
	reasonTrusted, hold := false, false
	if inc.Spec.Closed && inc.Status.State != v1alpha1.StateClosed && inc.GetAnnotations()[v1alpha1.AnnotationClosedReason] != "" {
		// Only an annotated close needs the answer: without one, closedBy says user whatever the policy is.
		trust, err := e.closedReason.Check(ctx)
		if err != nil {
			// A policy that could not be read says nothing about it. Recording "user" now would be
			// for good (Closed is final): the observation fails and is retried.
			return reconciler.ExternalObservation{}, fmt.Errorf("cannot decide whether the closed-reason annotation may be believed: %w", err)
		}
		reasonTrusted = trust.Believed
		if trust.Differs {
			hold = e.closedSettle.waiting(inc.UID, now)
		} else {
			e.closedSettle.forget(inc.UID)
		}
		if !reasonTrusted {
			if hold {
				e.log.Info("the closed-reason policy is not what this controller's chart rendered: the close is held, in case an upgrade is under way", "incident", inc.Namespace+"/"+inc.Name, "why", trust.Why)
			} else {
				e.log.Info("the closed-reason annotation is not believed: the close is recorded as by user", "incident", inc.Namespace+"/"+inc.Name, "why", trust.Why)
			}
		}
	}
	var changes []change
	var consumed bool
	if !hold {
		changes, consumed = applySpec(inc, now, reasonTrusted)
	}
	e.plan = plan{changes: changes, consumeApplied: consumed, scrubSpec: staleSpec}
	var policy policyIssue
	if e.identity != nil && e.cfg.Tenancy.Tenant(inc.Namespace) && hasScripts(inc.Spec.ConfinedHowToFix) {
		// Live (briefly cached): without the admission policy no tenant identity is made.
		policy.reason, policy.message = e.identity.PolicyState(ctx, false)
	}
	e.plan.changes = append(e.plan.changes, syncScriptsRefused(e.cfg.Tenancy, inc, policy, now)...)
	e.plan.changes = append(e.plan.changes, observeAlert(inc, e.cfg, e.readAlert(ctx, inc, now), now)...)
	if !e.cfg.Tenancy.Tenant(inc.Namespace) {
		// A tenant incident's applyAction (spec.confinedHowToFix.applyAction) is the portal's alone:
		// the controller neither watches its target nor re-targets it, and status.howToFix.applyAction
		// on a tenant incident is refused (refusal).
		e.plan.changes = append(e.plan.changes, observeApplyAction(inc, e.readApplyTarget(ctx, inc, now), now)...)
	}
	e.plan.changes = append(e.plan.changes, observeBudget(inc, now)...)
	retryLogs(inc, e.started, now)

	sort.Slice(pods, func(i, j int) bool { return pods[i].CreationTimestamp.Before(&pods[j].CreationTimestamp) })
	for i := range pods {
		pod := &pods[i]
		if pod.DeletionTimestamp != nil {
			continue
		}
		if isProbe(pod) {
			e.observeProbe(inc, pod, now)
			continue
		}
		if !e.pods.confinedRun(inc, pod) {
			// A tenant incident reads only runs made under its namespace's identity (invariant 2):
			// this pod is deleted unread, whatever it printed.
			e.plan.stale = append(e.plan.stale, *pod)
			continue
		}
		cur := currentScript(e.cfg.Tenancy, inc)
		r, done := resultOf(pod, e.cfg.CheckTimeout, now)
		if done && !e.identityStable(ctx, inc, pod) {
			// The identity was swept or recreated while the run was going: a 403 on everything says
			// nothing about the incident. The run is dropped unrecorded and the check runs again.
			e.log.Info("dropped a tenant check run: its identity changed during the run", "pod", pod.Name)
			e.plan.stale = append(e.plan.stale, *pod)
			continue
		}
		switch {
		case !done && r.script == cur && e.plan.live == nil:
			e.plan.live = pod
		case !done:
			e.plan.stale = append(e.plan.stale, *pod)
		default:
			// The result of a script that is no longer current is dropped: the state it tested
			// has moved on. A result recorded before, whose pod outlived a failed delete, records
			// the same result again and changes nothing.
			if r.script == cur {
				first := firstRun(inc, r.script)
				e.plan.changes = append(e.plan.changes, record(inc, e.cfg, r, now)...)
				e.runs.seen(inc.UID, r.at)
				if f := noVerdictOnFirstRun(r, first); f != nil && e.plan.noVerdict == nil {
					e.plan.noVerdict = f
				}
			}
			e.plan.stale = append(e.plan.stale, *pod)
		}
	}
	syncChecksUnknown(inc, now)
	e.plan.dirty = consumed || !equality.Semantic.DeepEqual(before, &inc.Status)
	lastRun := e.runs.get(inc.UID)
	e.plan.due = e.plan.live == nil && policy.message == "" && checkDue(inc, e.cfg, lastRun, now)
	e.plan.requestReanalysis = staleReanalysisDue(inc)
	if e.plan.noVerdict != nil && !noVerdictReanalysisDue(inc) {
		e.plan.noVerdict = nil
	}
	e.plan.probe = policy.message == "" && !e.plan.probing && e.plan.probed == "" && e.plan.noVerdict == nil && probeDue(e.cfg.Tenancy, inc)
	e.plan.from = checkFrom(inc, lastRun)
	if inc.Status.State == v1alpha1.StateClosed {
		// Once persisted it leaves this controller's cache (CacheByObject), and the Closed
		// controller takes it over: nothing of it is kept here.
		e.closedSettle.forget(inc.UID)
		e.runs.forget(inc.UID)
		e.alertReads.forget(inc.UID)
		if e.targetReads != nil {
			e.targetReads.forget(inc.UID)
		}
	}

	inc.SetConditions(prv1.Available())

	if e.plan.dirty || len(e.plan.stale) > 0 || e.plan.due || e.plan.requestReanalysis ||
		e.plan.noVerdict != nil || e.plan.probe || e.plan.probed != "" || e.plan.scrubSpec {
		return reconciler.ExternalObservation{ResourceExists: true, ResourceUpToDate: false, Diff: e.plan.String()}, nil
	}
	return reconciler.ExternalObservation{ResourceExists: true, ResourceUpToDate: true}, nil
}

// identityStable reports whether a finished check pod of inc ran under the identity that exists now.
// A platform incident's always did. A tenant pod carries the generation (service account and
// RoleBinding UIDs) it started under; if either was deleted or recreated since, or the pod carries
// none, its run is indeterminate.
func (e *external) identityStable(ctx context.Context, inc *v1alpha1.Incident, pod *corev1.Pod) bool {
	if e.identity == nil || !e.cfg.Tenancy.Tenant(inc.Namespace) {
		return true // no identity is managed (Setup always builds one)
	}
	want := pod.Annotations[annotationIdentity]
	if want == "" {
		return false
	}
	got, err := e.identity.Generation(ctx, inc.Namespace)
	return err == nil && got == want
}

// Create is never called: Observe always finds the Incident.
func (e *external) Create(context.Context, resource.Managed) error {
	return nil
}

// Update persists the status Observe computed, then consumes spec.applied, deletes the stale check
// pods, and starts the next check when it is due. The status goes first, so a check result or a
// consumed spec.applied is never lost with its pod or its flag.
func (e *external) Update(ctx context.Context, mg resource.Managed) error {
	inc, ok := mg.(*v1alpha1.Incident)
	if !ok {
		return errNotIncident
	}

	if e.plan.dirty {
		if err := e.kube.Status().Update(ctx, inc); err != nil {
			return fmt.Errorf("cannot persist incident status: %w", err)
		}
		for _, c := range e.plan.changes {
			e.rec.Event(inc, event.Normal(event.Reason(c.reason), actionReconcile, c.message))
			e.log.Info(c.message, append([]any{"reason", c.reason}, c.kv...)...)
		}
	}
	if e.plan.consumeApplied || e.plan.scrubSpec {
		if e.plan.consumeApplied {
			inc.Spec.Applied = false
		}
		scrubSpec(inc)
		if err := e.kube.Update(ctx, inc); err != nil {
			return fmt.Errorf("cannot write spec (applied, reanalysis feedback): %w", err)
		}
	}
	for i := range e.plan.stale {
		if err := e.kube.Delete(ctx, &e.plan.stale[i], client.PropagationPolicy("Background")); resource.IgnoreNotFound(err) != nil {
			return fmt.Errorf("cannot delete check pod %s: %w", e.plan.stale[i].Name, err)
		}
	}
	if e.plan.requestReanalysis {
		if err := e.requestReanalysis(ctx, inc); err != nil {
			return err
		}
	}
	if e.plan.probed != "" {
		if err := e.markProbed(ctx, inc, e.plan.probed); err != nil {
			return err
		}
	}
	if e.plan.noVerdict != nil {
		requested, err := e.requestNoVerdictReanalysis(ctx, inc, *e.plan.noVerdict)
		if err != nil || requested {
			// The writer re-analyzes now: no check or probe of this analysis is worth starting.
			return err
		}
	}
	if e.plan.probe {
		if err := e.startProbe(ctx, inc); err != nil {
			return err
		}
	}
	if e.plan.due {
		return e.startCheck(ctx, inc, currentScript(e.cfg.Tenancy, inc))
	}
	// Retention is not done here: provider-runtime writes the status after a successful Update,
	// which a delete here would race. The Resolved and Closed controllers delete (retain).
	return nil
}

// Delete removes every check pod and ConfigMap of the incident.
func (e *external) Delete(ctx context.Context, mg resource.Managed) error {
	inc, ok := mg.(*v1alpha1.Incident)
	if !ok {
		return errNotIncident
	}
	pods, cms, err := e.list(ctx, inc)
	if err != nil {
		return err
	}
	for i := range pods {
		if err := e.kube.Delete(ctx, &pods[i], client.PropagationPolicy("Background")); resource.IgnoreNotFound(err) != nil {
			return fmt.Errorf("cannot delete check pod %s: %w", pods[i].Name, err)
		}
	}
	for i := range cms {
		if err := e.kube.Delete(ctx, &cms[i]); resource.IgnoreNotFound(err) != nil {
			return fmt.Errorf("cannot delete check ConfigMap %s: %w", cms[i].Name, err)
		}
	}
	return nil
}

func (e *external) list(ctx context.Context, inc *v1alpha1.Incident) ([]corev1.Pod, []corev1.ConfigMap, error) {
	opts := []client.ListOption{client.InNamespace(e.pods.Namespace), client.MatchingLabels(selector(inc))}
	var pods corev1.PodList
	if err := e.kube.List(ctx, &pods, opts...); err != nil {
		return nil, nil, fmt.Errorf("cannot list check pods: %w", err)
	}
	var cms corev1.ConfigMapList
	if err := e.kube.List(ctx, &cms, opts...); err != nil {
		return nil, nil, fmt.Errorf("cannot list check ConfigMaps: %w", err)
	}
	return pods.Items, cms.Items, nil
}

// readAlert reads whether the Alert in spec.alertRef of an Open or Verifying incident exists, at
// most once a poll interval. Only a NotFound that names the Alert counts as gone: a missing Alert
// CRD, a denied read or an unreachable API server leave it unread.
func (e *external) readAlert(ctx context.Context, inc *v1alpha1.Incident, now time.Time) alertState {
	if e.alerts == nil {
		return alertUnread
	}
	if s := inc.Status.State; s != v1alpha1.StateOpen && s != v1alpha1.StateVerifying {
		return alertUnread
	}
	if last := e.alertReads.get(inc.UID); !last.IsZero() && now.Sub(last) < e.cfg.PollInterval {
		return alertUnread
	}
	e.alertReads.seen(inc.UID, now)
	ref := inc.Spec.AlertRef
	alert := &metav1.PartialObjectMetadata{}
	alert.SetGroupVersionKind(AlertGroupVersionKind)
	err := e.alerts.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, alert)
	switch {
	case err == nil:
		return alertFound
	case alertNotFoundErr(err, ref.Name):
		return alertNotFound
	}
	e.log.Debug("cannot read the incident's Alert", "alert", ref.Namespace+"/"+ref.Name, "error", err.Error())
	return alertUnread
}

// alertNotFoundErr reports whether err is the API server's NotFound for the Alert named name. A
// NotFound for the resource type itself, from a REST mapping that outlived the Alert CRD, names
// no object.
func alertNotFoundErr(err error, name string) bool {
	var st apierrors.APIStatus
	if !errors.As(err, &st) {
		return false
	}
	s := st.Status()
	return s.Reason == metav1.StatusReasonNotFound && s.Details != nil && s.Details.Name == name
}

// readApplyTarget reads from discovery whether the cluster serves the target of an Open or
// Verifying incident's applyAction, the states in which the portal can send it: at most once a
// poll interval for the same target, and at once for a new one. nil: it was not read. A failed
// read is logged and not counted, so the next reconcile reads again; it changes no state, like a
// check that gives no verdict.
//
// When the target is not served but other versions of its resource are, it also decides whether
// the applyAction can be re-targeted (planRetarget); a failed CRD read is treated like a failed
// discovery read.
func (e *external) readApplyTarget(ctx context.Context, inc *v1alpha1.Incident, now time.Time) *applyTarget {
	a := applyActionOf(inc)
	if a == nil || e.discovery == nil || e.targetReads == nil {
		return nil
	}
	if s := inc.Status.State; s != v1alpha1.StateOpen && s != v1alpha1.StateVerifying {
		return nil
	}
	target := a.APIVersion + " " + a.Resource
	if !e.targetReads.due(inc.UID, target, now, e.cfg.PollInterval) {
		return nil
	}
	t, err := lookupApplyTarget(e.discovery, a.APIVersion, a.Resource)
	if err != nil {
		e.log.Info("cannot read whether the cluster serves the applyAction target; ApplyActionStale unchanged",
			"apiVersion", a.APIVersion, "resource", a.Resource, "error", err.Error())
		return nil
	}
	if !t.served && len(t.versions) > 0 && e.crds != nil {
		r, err := planRetarget(ctx, e.crds, a, t.versions)
		if err != nil {
			e.log.Info("cannot read whether the applyAction can be re-targeted; ApplyActionStale unchanged",
				"apiVersion", a.APIVersion, "resource", a.Resource, "error", err.Error())
			return nil
		}
		t.retarget = &r
	}
	e.targetReads.seen(inc.UID, target, now)
	return &t
}

// maxRequestAttempts bounds the conflicts requestReanalysis retries.
const maxRequestAttempts = 3

// requestReanalysis sets spec.reanalysis to the controller's request, cause ApplyActionStale, and
// in the same patch records the episode it asks for (v1alpha1.AnnotationStaleReanalysis), so the
// request and its record land together or not at all. It runs after the status write that made
// ApplyActionStale True, so the episode the request answers is persisted first. It patches
// spec.reanalysis and that one annotation, with a JSON merge patch that carries the
// resourceVersion read: a write in between, such as a person's request, makes it conflict, and the
// incident is read again and the guards checked again before another attempt. The same holds for a
// reconcile that runs on a cached incident from before the controller's own request: its patch
// conflicts, and the fresh read finds the request pending.
func (e *external) requestReanalysis(ctx context.Context, inc *v1alpha1.Incident) error {
	cur := inc
	for range maxRequestAttempts {
		if !staleReanalysisDue(cur) {
			return nil
		}
		episode := cur.GetCondition(v1alpha1.TypeApplyActionStale)
		// staleReanalysisDue checked that it parses and is under the budget.
		requests, _ := staleRequests(cur)
		patch, err := json.Marshal(map[string]any{
			"metadata": map[string]any{
				"resourceVersion": cur.ResourceVersion,
				"annotations": map[string]any{
					v1alpha1.AnnotationStaleReanalysis: recordValue(episode, reanalysisCount(cur)),
					v1alpha1.AnnotationStaleReanalyses: strconv.Itoa(requests + 1),
				},
			},
			"spec": map[string]any{"reanalysis": v1alpha1.ReanalysisRequest{
				Cause:    v1alpha1.ReanalysisCauseApplyActionStale,
				Feedback: v1alpha1.ReanalysisFeedbackApplyActionStale,
			}},
		})
		if err != nil {
			return fmt.Errorf("cannot encode the reanalysis request: %w", err)
		}
		// The patch's response refreshes cur. When cur is inc, the reconciler's next status write
		// carries the new resourceVersion; after a conflict, inc keeps its old one and that write
		// conflicts and is retried, never overwriting what was read.
		err = e.kube.Patch(ctx, cur, client.RawPatch(types.MergePatchType, patch))
		if err == nil {
			msg := "requested a reanalysis, cause ApplyActionStale: " + episode.Message
			e.rec.Event(cur, event.Normal(event.Reason(reasonReanalysisRequested), actionReconcile, msg))
			e.log.Info(msg, "reason", reasonReanalysisRequested, "cause", string(v1alpha1.ReanalysisCauseApplyActionStale),
				"state", string(cur.Status.State))
			return nil
		}
		if !apierrors.IsConflict(err) {
			return fmt.Errorf("cannot request a reanalysis: %w", err)
		}
		fresh := &v1alpha1.Incident{}
		if err := e.reader.Get(ctx, client.ObjectKeyFromObject(cur), fresh); err != nil {
			return fmt.Errorf("cannot read the incident again to request a reanalysis: %w", err)
		}
		cur = fresh
	}
	return fmt.Errorf("cannot request a reanalysis: %d conflicting writes", maxRequestAttempts)
}

// reasonReanalysisRequested is the Event and log reason of the controller's reanalysis request.
const reasonReanalysisRequested = "ReanalysisRequested"

// startCheck creates the check pod, then the ConfigMap with its script, owned by the pod. The
// kubelet waits for the ConfigMap before it starts the container.
func (e *external) startCheck(ctx context.Context, inc *v1alpha1.Incident, s v1alpha1.Script) error {
	gen, err := e.identity.Ensure(ctx, inc.Namespace)
	if err != nil {
		return err
	}
	pod := e.pods.Pod(inc, s, e.plan.from)
	stampIdentity(pod, gen)
	if err := e.kube.Create(ctx, pod); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("cannot create check pod: %w", err)
		}
		if err := e.kube.Get(ctx, client.ObjectKeyFromObject(pod), pod); err != nil {
			return fmt.Errorf("cannot get check pod: %w", err)
		}
	}
	if err := e.kube.Create(ctx, e.pods.ConfigMap(inc, pod, s)); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("cannot create check ConfigMap: %w", err)
	}
	e.log.Debug("started check", "script", s, "pod", pod.Name)
	return nil
}
