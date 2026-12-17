package incident

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/krateo-platformops/provider-runtime/pkg/logging"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// Identity makes the identity a tenant incident's checks run under: a service account in the
// checks namespace, and a RoleBinding in the tenant namespace that binds it to the namespaced read
// ClusterRole. A RoleBinding grants a ClusterRole's rules inside its own namespace only, so the
// service account reads that one namespace, no cluster-scoped object and no other namespace.
type Identity struct {
	kube   client.Client
	reader client.Reader
	// Namespace is the checks namespace, where the service accounts live.
	namespace string
	// Role is the ClusterRole the RoleBindings name.
	Role    string
	tenancy Tenancy
	// Policy names the ValidatingAdmissionPolicy, and its binding of the same name, that confine
	// the RoleBindings this controller writes. Without both, live, no tenant identity is made and
	// no tenant check runs.
	Policy string

	// WantPolicyHash and WantBindingHash are the fingerprints of the policy and binding the chart
	// rendered (PolicyFingerprint, BindingFingerprint). The live ones must match: a policy edited to
	// let more through is as good as none.
	WantPolicyHash  string
	WantBindingHash string

	mu          sync.Mutex
	policyAt    time.Time
	policyReas  prv1.ConditionReason
	policyProbl string
}

// policyCacheFor is how long a policy check is reused by PolicyProblem(force=false), so one reconcile
// of many incidents reads it once. Ensure always reads it live.
const policyCacheFor = 10 * time.Second

// WithPolicy names the admission policy the identity depends on.
func (i *Identity) WithPolicy(name string) *Identity {
	i.Policy = name
	return i
}

// WithPolicyHashes sets the fingerprints the live policy and binding must have.
func (i *Identity) WithPolicyHashes(policy, binding string) *Identity {
	i.WantPolicyHash, i.WantBindingHash = policy, binding
	return i
}

// PolicyProblem is PolicyState without the reason.
func (i *Identity) PolicyProblem(ctx context.Context, force bool) string {
	_, msg := i.PolicyState(ctx, force)
	return msg
}

// PolicyState reads, live, whether the admission policy and its binding exist, are the ones the chart
// rendered (their fingerprints), and deny; it returns "" and "" when all hold, else the reason
// (AdmissionPolicyMissing, AdmissionPolicyDrifted) and what is wrong. force skips the short cache. An
// unreadable policy is a problem too: it fails closed.
func (i *Identity) PolicyState(ctx context.Context, force bool) (prv1.ConditionReason, string) {
	if i == nil {
		return v1alpha1.ReasonAdmissionPolicyMissing, "no tenant identity is configured"
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if !force && !i.policyAt.IsZero() && time.Since(i.policyAt) < policyCacheFor {
		return i.policyReas, i.policyProbl
	}
	i.policyReas, i.policyProbl = i.readPolicy(ctx)
	i.policyAt = time.Now()
	return i.policyReas, i.policyProbl
}

func (i *Identity) readPolicy(ctx context.Context) (prv1.ConditionReason, string) {
	missing := v1alpha1.ReasonAdmissionPolicyMissing
	if i.Policy == "" {
		return missing, "no admission policy is configured for the tenant RoleBindings"
	}
	var p admissionregistrationv1.ValidatingAdmissionPolicy
	if err := i.reader.Get(ctx, types.NamespacedName{Name: i.Policy}, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return missing, fmt.Sprintf("the ValidatingAdmissionPolicy %s does not exist", i.Policy)
		}
		return missing, fmt.Sprintf("cannot read the ValidatingAdmissionPolicy %s: %v", i.Policy, err)
	}
	var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
	if err := i.reader.Get(ctx, types.NamespacedName{Name: i.Policy}, &b); err != nil {
		if apierrors.IsNotFound(err) {
			return missing, fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s does not exist", i.Policy)
		}
		return missing, fmt.Sprintf("cannot read the ValidatingAdmissionPolicyBinding %s: %v", i.Policy, err)
	}
	drifted := v1alpha1.ReasonAdmissionPolicyDrifted
	if i.WantPolicyHash == "" || i.WantBindingHash == "" {
		return drifted, "no fingerprint of the admission policy is configured, so it cannot be verified"
	}
	if b.Spec.PolicyName != i.Policy {
		return drifted, fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s binds policy %q, not %s", i.Policy, b.Spec.PolicyName, i.Policy)
	}
	if !slices.Contains(b.Spec.ValidationActions, admissionregistrationv1.Deny) {
		return drifted, fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s does not deny (actions %v)", i.Policy, b.Spec.ValidationActions)
	}
	if got := PolicyFingerprint(&p); got != i.WantPolicyHash {
		return drifted, fmt.Sprintf("the ValidatingAdmissionPolicy %s is not what the chart rendered (fingerprint %s, want %s): it was edited", i.Policy, got[:12], i.WantPolicyHash[:12])
	}
	if got := BindingFingerprint(&b); got != i.WantBindingHash {
		return drifted, fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s is not what the chart rendered (fingerprint %s, want %s): it was edited", i.Policy, got[:12], i.WantBindingHash[:12])
	}
	return "", ""
}

// errPolicy is returned by Ensure when the admission policy is missing: no identity is made.
type errPolicy string

func (e errPolicy) Error() string { return "tenant identities are not made: " + string(e) }

// Generation names the current incarnation of tenant namespace ns's identity: the UIDs of its service
// account and RoleBinding, read live. A check pod carries the generation it started under; a pod
// whose generation is not the current one ran while the identity was swept or recreated, and what it
// saw (a 403 on everything, typically) says nothing about the incident.
func (i *Identity) Generation(ctx context.Context, ns string) (string, error) {
	if i == nil {
		return "", fmt.Errorf("no tenant identity is configured")
	}
	var sa corev1.ServiceAccount
	if err := i.reader.Get(ctx, types.NamespacedName{Namespace: i.namespace, Name: ServiceAccountName(ns)}, &sa); err != nil {
		return "", err
	}
	var rb rbacv1.RoleBinding
	if err := i.reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: BindingName}, &rb); err != nil {
		return "", err
	}
	return string(sa.UID) + "/" + string(rb.UID), nil
}

// NewIdentity returns the Identity of tenants in tenancy. Role is set by the caller (SetRole).
func NewIdentity(kube client.Client, reader client.Reader, checksNamespace string, t Tenancy) *Identity {
	return &Identity{kube: kube, reader: reader, namespace: checksNamespace, tenancy: t}
}

// WithRole names the ClusterRole the tenant RoleBindings use.
func (i *Identity) WithRole(role string) *Identity {
	i.Role = role
	return i
}

func (i *Identity) labels() map[string]string {
	return map[string]string{LabelManagedBy: managedBy, labelIdentity: identityTenant}
}

// serviceAccount is the service account of tenant namespace ns.
func (i *Identity) serviceAccount(ns string) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
		Name:        ServiceAccountName(ns),
		Namespace:   i.namespace,
		Labels:      i.labels(),
		Annotations: map[string]string{annotationTenantNamespace: ns},
	}}
}

// Subjects are who the RoleBinding of tenant namespace ns binds: the namespace's check service
// account, and the namespace's group when a prefix is configured. Nothing else.
func (i *Identity) Subjects(ns string) []rbacv1.Subject {
	s := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: ServiceAccountName(ns), Namespace: i.namespace}}
	if g := i.tenancy.Group(ns); g != "" {
		s = append(s, rbacv1.Subject{Kind: rbacv1.GroupKind, APIGroup: rbacv1.GroupName, Name: g})
	}
	return s
}

func (i *Identity) roleRef() rbacv1.RoleRef {
	return rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: i.Role}
}

func (i *Identity) binding(ns string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: BindingName, Namespace: ns, Labels: i.labels()},
		RoleRef:    i.roleRef(),
		Subjects:   i.Subjects(ns),
	}
}

// Ensure makes the service account and the RoleBinding of tenant namespace ns exist and be what
// they should. It returns nil only when both exist: the caller creates no pod before that, and never
// falls back to another identity. A platform namespace has none and gets nil.
func (i *Identity) Ensure(ctx context.Context, ns string) (string, error) {
	if i == nil || !i.tenancy.Tenant(ns) {
		return "", nil
	}
	if i.Role == "" {
		return "", fmt.Errorf("no tenant check role is configured: tenant incident checks cannot run")
	}
	if p := i.PolicyProblem(ctx, true); p != "" {
		return "", errPolicy(p)
	}
	sa := i.serviceAccount(ns)
	if err := i.reader.Get(ctx, client.ObjectKeyFromObject(sa), &corev1.ServiceAccount{}); err != nil {
		if !apierrors.IsNotFound(err) {
			return "", fmt.Errorf("cannot read service account %s: %w", sa.Name, err)
		}
		if err := i.kube.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("cannot create service account %s: %w", sa.Name, err)
		}
	}
	want := i.binding(ns)
	got := &rbacv1.RoleBinding{}
	err := i.reader.Get(ctx, client.ObjectKeyFromObject(want), got)
	switch {
	case apierrors.IsNotFound(err):
		if err := i.kube.Create(ctx, want); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("cannot create RoleBinding %s/%s: %w", ns, want.Name, err)
		}
	case err != nil:
		return "", fmt.Errorf("cannot read RoleBinding %s/%s: %w", ns, want.Name, err)
	case got.RoleRef != want.RoleRef:
		// A roleRef cannot be updated.
		if err := i.kube.Delete(ctx, got); client.IgnoreNotFound(err) != nil {
			return "", fmt.Errorf("cannot replace RoleBinding %s/%s: %w", ns, want.Name, err)
		}
		if err := i.kube.Create(ctx, want); err != nil && !apierrors.IsAlreadyExists(err) {
			return "", fmt.Errorf("cannot recreate RoleBinding %s/%s: %w", ns, want.Name, err)
		}
	case !equality.Semantic.DeepEqual(got.Subjects, want.Subjects):
		// The subjects are what the configuration says now (a changed group prefix, a foreign
		// subject): put them back.
		got.Subjects = want.Subjects
		if err := i.kube.Update(ctx, got); err != nil {
			return "", fmt.Errorf("cannot correct RoleBinding %s/%s: %w", ns, want.Name, err)
		}
	}
	return i.Generation(ctx, ns)
}

// Sweeper deletes the identity of tenant namespaces that no longer need it, once a tick.
type Sweeper struct {
	id *Identity
	// Interval is the time between sweeps.
	Interval time.Duration
	Now      func() time.Time
	Log      logging.Logger

	mu sync.Mutex
	// lastLive is when each tenant namespace last had a live incident with confined scripts, as
	// this process saw it. A namespace never seen live is dated by its service account.
	lastLive map[string]time.Time
}

// NewSweeper returns a Sweeper of id's tenant identities.
func NewSweeper(id *Identity, interval time.Duration, log logging.Logger) *Sweeper {
	return &Sweeper{id: id, Interval: interval, Now: time.Now, Log: log, lastLive: map[string]time.Time{}}
}

// SetupSweeper adds the sweeper to the manager. It runs on the leader.
func SetupSweeper(mgr ctrl.Manager, s *Sweeper) error {
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		t := time.NewTicker(s.Interval)
		defer t.Stop()
		for {
			if err := s.Sweep(ctx); err != nil {
				s.Log.Info("tenant check identities not swept", "error", err.Error())
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	}))
}

// liveWithConfined reports whether an incident still needs a confined identity: it is not
// Resolved or Closed, and it carries confined scripts.
func liveWithConfined(inc *v1alpha1.Incident) bool {
	if s := inc.Status.State; s == v1alpha1.StateClosed || s == v1alpha1.StateResolved {
		return false
	}
	return hasScripts(inc.Spec.ConfinedHowToFix)
}

// Sweep deletes the service account and RoleBinding of every tenant namespace that is gone, or
// Terminating, or has had no live incident with confined scripts for the grace period. They are
// recreated on demand by Ensure.
func (s *Sweeper) Sweep(ctx context.Context) error {
	now := s.Now()
	var incs v1alpha1.IncidentList
	if err := s.id.kube.List(ctx, &incs); err != nil {
		return fmt.Errorf("cannot list incidents: %w", err)
	}
	live := map[string]bool{}
	for i := range incs.Items {
		inc := &incs.Items[i]
		if s.id.tenancy.Tenant(inc.Namespace) && liveWithConfined(inc) {
			live[inc.Namespace] = true
		}
	}
	var sas corev1.ServiceAccountList
	if err := s.id.reader.List(ctx, &sas, client.InNamespace(s.id.namespace), client.MatchingLabels(s.id.labels())); err != nil {
		return fmt.Errorf("cannot list tenant service accounts: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for ns := range live {
		s.lastLive[ns] = now
	}
	var failed []error
	for i := range sas.Items {
		sa := &sas.Items[i]
		ns := sa.Annotations[annotationTenantNamespace]
		if ns == "" {
			continue
		}
		gone, err := s.namespaceGone(ctx, ns)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		if !gone {
			if live[ns] {
				if _, err := s.id.Ensure(ctx, ns); err != nil {
					failed = append(failed, err)
				}
				continue
			}
			last, ok := s.lastLive[ns]
			if !ok {
				last = sa.CreationTimestamp.Time
			}
			if now.Sub(last) < s.id.tenancy.Grace {
				// Kept: make sure it is what the configuration says (a changed group prefix
				// rewrites its RoleBinding's subjects).
				if _, err := s.id.Ensure(ctx, ns); err != nil {
					failed = append(failed, err)
				}
				continue
			}
		}
		if err := s.remove(ctx, sa, ns); err != nil {
			failed = append(failed, err)
			continue
		}
		delete(s.lastLive, ns)
		s.Log.Info("deleted a tenant check identity", "namespace", ns, "namespaceGone", gone)
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d tenant identities not swept, first: %w", len(failed), failed[0])
	}
	return nil
}

func (s *Sweeper) namespaceGone(ctx context.Context, ns string) (bool, error) {
	var n corev1.Namespace
	err := s.id.reader.Get(ctx, types.NamespacedName{Name: ns}, &n)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot read namespace %s: %w", ns, err)
	}
	return n.DeletionTimestamp != nil, nil
}

// remove deletes the RoleBinding first, so the service account never outlives the rights it
// carries.
func (s *Sweeper) remove(ctx context.Context, sa *corev1.ServiceAccount, ns string) error {
	rb := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: BindingName, Namespace: ns}}
	if err := s.id.kube.Delete(ctx, rb); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("cannot delete RoleBinding %s/%s: %w", ns, BindingName, err)
	}
	if err := s.id.kube.Delete(ctx, sa); client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("cannot delete service account %s: %w", sa.Name, err)
	}
	return nil
}
