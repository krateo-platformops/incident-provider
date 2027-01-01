package incident

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

const (
	tenantA    = "tenant-a"
	testPolicy = "incident-provider-tenant-bindings"
)

var tenantScripts = &v1alpha1.HowToFix{Precondition: "kubectl get cm canary", Apply: "true", Verify: "exit 0"}

// tenantIncident is an Open incident in a tenant namespace, with confined scripts and no legacy
// ones.
func tenantIncident(ns string, opts ...incOpt) *v1alpha1.Incident {
	inc := newIncident(v1alpha1.StateOpen, func(i *v1alpha1.Incident) {
		i.Namespace = ns
		i.Spec.AlertRef.Namespace = ns
		i.Status.HowToFix = nil
		i.Spec.ConfinedHowToFix = tenantScripts.DeepCopy()
	})
	for _, o := range opts {
		o(inc)
	}
	return inc
}

func TestServiceAccountNameIsInjective(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	if got := ServiceAccountName("tenant-a"); got != "incident-check-ns-tenant-a" {
		t.Errorf("got %s", got)
	}
	// The collision an earlier, truncating-and-hashing scheme allowed: a long victim namespace and a
	// shorter, crafted one made of the victim's first 36 characters, a dash and 8 hex digits shared one
	// service account. Whatever the crafted name, it must now differ from the victim's.
	victim := "tenant-with-a-rather-long-name-for-the-victim-team-x"
	crafted := victim[:36] + "-948f0ebb"
	if ServiceAccountName(victim) == ServiceAccountName(crafted) {
		t.Fatalf("the victim %q and the crafted %q share a service account: %s", victim, crafted, ServiceAccountName(victim))
	}
	// A 63-character namespace, the longest there is, keeps its whole name.
	longest := strings.Repeat("n", 63)
	sa := ServiceAccountName(longest)
	if sa != "incident-check-ns-"+longest || len(sa) > 253 || !valid.MatchString(sa) {
		t.Errorf("the longest namespace gave %q", sa)
	}
	// No two of these namespaces share a name.
	seen := map[string]string{}
	for _, ns := range []string{"a", "a-", "a-b", "ab", victim, crafted, longest, longest[:62], longest[:62] + "m", "incident-check-ns-a", "check-ns-a"} {
		n := ServiceAccountName(ns)
		if other, ok := seen[n]; ok {
			t.Errorf("%q and %q share %s", ns, other, n)
		}
		seen[n] = ns
	}
}

func TestTenantIsEverythingButThePlatformNamespaces(t *testing.T) {
	ten := Tenancy{Platform: []string{"krateo-system"}}
	for ns, want := range map[string]bool{"krateo-system": false, "tenant-a": true, "kube-system": true, "": true} {
		if got := ten.Tenant(ns); got != want {
			t.Errorf("Tenant(%q) = %v, want %v", ns, got, want)
		}
	}
	// Fail closed: no platform namespace configured means no platform incident.
	if !(Tenancy{}).Tenant("krateo-system") {
		t.Error("an empty platform list must make every namespace a tenant's")
	}
}

func TestTenantIncidentRunsOnlyItsConfinedScripts(t *testing.T) {
	legacy := &v1alpha1.HowToFix{Precondition: "kubectl get nodes", Verify: "exit 0"}
	cases := []struct {
		name       string
		inc        *v1alpha1.Incident
		wantScript v1alpha1.Script
		wantRefuse prv1.ConditionReason
	}{
		{"tenant, confined scripts", tenantIncident(tenantA), v1alpha1.ScriptPrecondition, ""},
		{"tenant, legacy scripts only", tenantIncident(tenantA, func(i *v1alpha1.Incident) {
			i.Spec.ConfinedHowToFix, i.Status.HowToFix = nil, legacy.DeepCopy()
		}), "", v1alpha1.ReasonTenantScriptsNotConfined},
		{"tenant, both fields", tenantIncident(tenantA, func(i *v1alpha1.Incident) { i.Status.HowToFix = legacy.DeepCopy() }),
			"", v1alpha1.ReasonTenantScriptsNotConfined},
		{"tenant, only an applyAction in the legacy field", tenantIncident(tenantA, func(i *v1alpha1.Incident) {
			i.Status.HowToFix = &v1alpha1.HowToFix{ApplyAction: &v1alpha1.ApplyAction{Verb: "delete", APIVersion: "v1", Resource: "pods", Name: "x"}}
		}), "", v1alpha1.ReasonTenantScriptsNotConfined},
		{"platform, only a confined applyAction", newIncident(v1alpha1.StateOpen, func(i *v1alpha1.Incident) {
			i.Spec.ConfinedHowToFix = &v1alpha1.HowToFix{ApplyAction: &v1alpha1.ApplyAction{Verb: "delete", APIVersion: "v1", Resource: "pods", Name: "x"}}
		}), "", v1alpha1.ReasonPlatformScriptsConfined},
		{"platform, legacy scripts", newIncident(v1alpha1.StateOpen), v1alpha1.ScriptPrecondition, ""},
		{"platform, confined scripts", newIncident(v1alpha1.StateOpen, func(i *v1alpha1.Incident) {
			i.Status.HowToFix = nil
			i.Spec.ConfinedHowToFix = tenantScripts.DeepCopy()
		}), "", v1alpha1.ReasonPlatformScriptsConfined},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := currentScript(testTenancy, tc.inc); got != tc.wantScript {
				t.Errorf("currentScript = %q, want %q", got, tc.wantScript)
			}
			changes := syncScriptsRefused(testTenancy, tc.inc, policyIssue{}, t0)
			c := tc.inc.GetCondition(v1alpha1.TypeScriptsRefused)
			if tc.wantRefuse == "" {
				if c.Status == metav1.ConditionTrue || len(changes) != 0 {
					t.Errorf("not refused, but condition %+v and changes %v", c, changes)
				}
				return
			}
			if c.Status != metav1.ConditionTrue || c.Reason != tc.wantRefuse || c.Message == "" {
				t.Errorf("want ScriptsRefused True with reason %s and a message, got %+v", tc.wantRefuse, c)
			}
			if len(changes) != 1 {
				t.Errorf("the refusal is announced once, got %d changes", len(changes))
			}
			if again := syncScriptsRefused(testTenancy, tc.inc, policyIssue{}, t0.Add(time.Minute)); len(again) != 0 {
				t.Errorf("a refusal already recorded is not announced again: %v", again)
			}
			// Moving the scripts to the right field lifts the refusal.
			if tc.inc.Namespace == tenantA {
				tc.inc.Status.HowToFix = nil
			} else {
				tc.inc.Spec.ConfinedHowToFix = nil
			}
			syncScriptsRefused(testTenancy, tc.inc, policyIssue{}, t0.Add(2*time.Minute))
			if c := tc.inc.GetCondition(v1alpha1.TypeScriptsRefused); c.Status != metav1.ConditionFalse {
				t.Errorf("want ScriptsRefused False once the scripts are in the right field, got %+v", c)
			}
		})
	}
}

// TestRefusedTenantIncidentStartsNoPod: a tenant incident with legacy scripts gets the condition and
// Observe plans no check, so Update creates no pod.
func TestRefusedTenantIncidentStartsNoPod(t *testing.T) {
	inc := tenantIncident(tenantA, func(i *v1alpha1.Incident) {
		i.Spec.ConfinedHowToFix, i.Status.HowToFix = nil, &v1alpha1.HowToFix{Precondition: "kubectl get nodes"}
	})
	k := newKube()
	e := newExternal(k, t0.Add(10*time.Minute))
	e.cfg.Tenancy, e.pods.Tenancy = testTenancy, testTenancy
	obs, err := e.Observe(context.Background(), inc)
	if err != nil {
		t.Fatal(err)
	}
	if e.plan.due {
		t.Error("a refused incident must not have a check due")
	}
	if c := inc.GetCondition(v1alpha1.TypeScriptsRefused); c.Status != metav1.ConditionTrue {
		t.Errorf("want ScriptsRefused True, got %+v", c)
	}
	if !obs.ResourceExists || obs.ResourceUpToDate {
		t.Errorf("the condition is a status change to persist: %+v", obs)
	}
	if err := e.Update(context.Background(), inc); err != nil {
		t.Fatal(err)
	}
	for _, c := range k.calls {
		if strings.HasPrefix(c, "create ") {
			t.Errorf("a refused incident created %q", c)
		}
	}
}

func TestTenantPodRunsUnderTheNamespaceServiceAccount(t *testing.T) {
	ten := CheckPods{Namespace: checksNamespace, Template: template, Timeout: time.Minute, Tenancy: testTenancy}
	pod := ten.Pod(tenantIncident(tenantA), v1alpha1.ScriptPrecondition, t0)
	if pod.Spec.ServiceAccountName != "incident-check-ns-tenant-a" || ptr.Deref(pod.Spec.AutomountServiceAccountToken, false) != true {
		t.Errorf("a tenant check pod runs as the namespace's service account, token mounted: %q", pod.Spec.ServiceAccountName)
	}
	if pod.Namespace != checksNamespace {
		t.Errorf("tenant check pods run in the checks namespace, got %q", pod.Namespace)
	}
	probe := ten.ProbePod(tenantIncident(tenantA))
	if probe.Spec.ServiceAccountName != "incident-check-ns-tenant-a" {
		t.Errorf("the probe of a tenant incident runs as the namespace's service account: %q", probe.Spec.ServiceAccountName)
	}
	plat := ten.Pod(newIncident(v1alpha1.StateOpen), v1alpha1.ScriptPrecondition, t0)
	if plat.Spec.ServiceAccountName != "incident-check" {
		t.Errorf("a platform check pod keeps the template's identity: %q", plat.Spec.ServiceAccountName)
	}
	// The template's identity never leaks into a tenant pod, whatever the template carries.
	tpl := template.DeepCopy()
	tpl.DeprecatedServiceAccount = "incident-check"
	odd := CheckPods{Namespace: checksNamespace, Template: *tpl, Timeout: time.Minute, Tenancy: testTenancy}
	if p := odd.Pod(tenantIncident(tenantA), v1alpha1.ScriptPrecondition, t0); p.Spec.DeprecatedServiceAccount != "" {
		t.Errorf("deprecatedServiceAccount survived: %q", p.Spec.DeprecatedServiceAccount)
	}
}

// TestPlatformIdentityOutputNeverReachesATenantIncident is invariant 2: a finished check pod of a
// tenant incident that did not run under the namespace's own service account is deleted unread. Its
// output reaches neither lastChecks, nor the ChecksUnknown message, nor an Event, nor a reanalysis
// feedback. It fails if confinedRun is bypassed. A platform incident reads the same pod as ever.
func TestPlatformIdentityOutputNeverReachesATenantIncident(t *testing.T) {
	const leak = "LEAK-from-another-namespace-0xC0FFEE"
	exitUnknown := exit(42)
	now := t0.Add(10 * time.Minute)

	run := func(t *testing.T, inc *v1alpha1.Incident, sa string) (*v1alpha1.Incident, *external, *kube) {
		t.Helper()
		pod := checkPod(inc, v1alpha1.ScriptPrecondition, t0, exitUnknown, t0.Add(5*time.Second))
		pod.Spec.ServiceAccountName = sa
		pod.Status.ContainerStatuses[0].State.Terminated.Message = leak
		k := newKube(pod)
		e := newExternal(k, now)
		e.cfg.Tenancy, e.pods.Tenancy = testTenancy, testTenancy
		// One unknown run is enough to stop the script, so the message path is exercised too.
		e.cfg.NoVerdictRuns = 1
		if _, err := e.Observe(context.Background(), inc); err != nil {
			t.Fatal(err)
		}
		return inc, e, k
	}
	texts := func(inc *v1alpha1.Incident, e *external) string {
		b := new(strings.Builder)
		if lc := inc.Status.LastChecks; lc != nil {
			for _, l := range []*v1alpha1.LastCheck{lc.Precondition, lc.Verify, lc.Apply} {
				if l != nil {
					b.WriteString(l.Output)
				}
			}
		}
		for _, c := range inc.Status.Conditions {
			b.WriteString(c.Message)
		}
		for _, c := range e.plan.changes {
			b.WriteString(c.message)
		}
		return b.String()
	}

	t.Run("the platform identity's run on a tenant incident is dropped", func(t *testing.T) {
		inc, e, _ := run(t, tenantIncident(tenantA), "incident-check")
		if s := texts(inc, e); strings.Contains(s, leak) {
			t.Fatalf("output of a platform-identity run reached a tenant incident: %q", s)
		}
		if lc := inc.Status.LastChecks; lc != nil && lc.Precondition != nil {
			t.Errorf("no result of that run may be recorded: %+v", lc.Precondition)
		}
		if len(e.plan.stale) != 1 {
			t.Errorf("the pod must be deleted, stale = %d", len(e.plan.stale))
		}
	})
	t.Run("another namespace's service account is no better", func(t *testing.T) {
		inc, e, _ := run(t, tenantIncident(tenantA), ServiceAccountName("tenant-b"))
		if s := texts(inc, e); strings.Contains(s, leak) {
			t.Fatalf("output of tenant-b's run reached tenant-a: %q", s)
		}
	})
	t.Run("a run under its own namespace's identity is recorded", func(t *testing.T) {
		inc, e, _ := run(t, tenantIncident(tenantA), ServiceAccountName(tenantA))
		if lc := inc.Status.LastChecks; lc == nil || lc.Precondition == nil || strings.Contains(texts(inc, e), leak) {
			t.Fatalf("its own run must be recorded, without what it printed: %q", texts(inc, e))
		}
	})
	t.Run("a platform incident keeps reading its platform run", func(t *testing.T) {
		inc, e, _ := run(t, newIncident(v1alpha1.StateOpen), "incident-check")
		if lc := inc.Status.LastChecks; lc == nil || lc.Precondition == nil || strings.Contains(texts(inc, e), leak) {
			t.Fatalf("a platform incident must record its run, without what it printed: %q", texts(inc, e))
		}
	})
	t.Run("an unconfined probe is dropped unread", func(t *testing.T) {
		inc := tenantIncident(tenantA)
		probe := ten().ProbePod(inc)
		probe.Spec.ServiceAccountName = "incident-check"
		probe.CreationTimestamp = metav1.NewTime(t0)
		probe.Status.Phase = corev1.PodFailed
		probe.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: containerName, State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{ExitCode: 42, Message: leak, FinishedAt: metav1.NewTime(t0.Add(time.Second))}}}}
		e := newExternal(newKube(*probe), now)
		e.cfg.Tenancy, e.pods.Tenancy = testTenancy, testTenancy
		if _, err := e.Observe(context.Background(), inc); err != nil {
			t.Fatal(err)
		}
		if e.plan.noVerdict != nil || e.plan.probed != "" {
			t.Errorf("an unconfined probe must not be read: noVerdict %+v, probed %q", e.plan.noVerdict, e.plan.probed)
		}
	})
}

func ten() CheckPods {
	return CheckPods{Namespace: checksNamespace, Template: template, Timeout: time.Minute, Tenancy: testTenancy}
}

func identityEnv(t *testing.T, tenancy Tenancy, objs ...client.Object) (*Identity, client.Client) {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, rbacv1.AddToScheme, admissionregistrationv1.AddToScheme, v1alpha1.SchemeBuilder.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	pol, bind := testPolicyObjects()
	objs = append(objs, pol, bind)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
	return NewIdentity(c, c, checksNamespace, tenancy).WithRole("incident-provider-check-reader-ns").WithPolicy(testPolicy).WithPolicyHashes(PolicyFingerprint(pol), BindingFingerprint(bind)), c
}

func nsObj(name string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func TestEnsureMakesTheServiceAccountAndTheBinding(t *testing.T) {
	ctx := context.Background()
	id, c := identityEnv(t, testTenancy, nsObj(tenantA))
	if _, err := id.Ensure(ctx, tenantA); err != nil {
		t.Fatal(err)
	}
	var sa corev1.ServiceAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: checksNamespace, Name: "incident-check-ns-tenant-a"}, &sa); err != nil {
		t.Fatalf("service account: %v", err)
	}
	if sa.Annotations[annotationTenantNamespace] != tenantA {
		t.Errorf("the service account records its namespace: %v", sa.Annotations)
	}
	var rb rbacv1.RoleBinding
	if err := c.Get(ctx, types.NamespacedName{Namespace: tenantA, Name: "incident-check"}, &rb); err != nil {
		t.Fatalf("binding: %v", err)
	}
	if rb.RoleRef.Kind != "ClusterRole" || rb.RoleRef.Name != "incident-provider-check-reader-ns" {
		t.Errorf("roleRef = %+v", rb.RoleRef)
	}
	want := []rbacv1.Subject{{Kind: "ServiceAccount", Name: "incident-check-ns-tenant-a", Namespace: checksNamespace}}
	if len(rb.Subjects) != 1 || rb.Subjects[0] != want[0] {
		t.Errorf("subjects = %+v, want exactly %+v", rb.Subjects, want)
	}
	// Idempotent.
	if _, err := id.Ensure(ctx, tenantA); err != nil {
		t.Errorf("a second Ensure: %v", err)
	}
	// A platform namespace gets nothing.
	if _, err := id.Ensure(ctx, "krateo-system"); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "krateo-system", Name: "incident-check"}, &rb); !apierrors.IsNotFound(err) {
		t.Errorf("a platform namespace must get no binding, got %v", err)
	}
}

func TestEnsureBindsTheNamespaceGroupWhenAPrefixIsSet(t *testing.T) {
	ctx := context.Background()
	tn := testTenancy
	tn.GroupPrefix = "krateo:incident-analysis:"
	id, c := identityEnv(t, tn, nsObj(tenantA))
	if _, err := id.Ensure(ctx, tenantA); err != nil {
		t.Fatal(err)
	}
	var rb rbacv1.RoleBinding
	if err := c.Get(ctx, types.NamespacedName{Namespace: tenantA, Name: "incident-check"}, &rb); err != nil {
		t.Fatal(err)
	}
	if len(rb.Subjects) != 2 || rb.Subjects[1].Kind != "Group" || rb.Subjects[1].Name != "krateo:incident-analysis:tenant-a" {
		t.Errorf("subjects = %+v, want the service account and the group of tenant-a", rb.Subjects)
	}
	// A binding that drifted (a foreign subject, another namespace's group) is put back.
	rb.Subjects = append(rb.Subjects[:1], rbacv1.Subject{Kind: "Group", APIGroup: rbacv1.GroupName, Name: "krateo:incident-analysis:tenant-b"},
		rbacv1.Subject{Kind: "User", APIGroup: rbacv1.GroupName, Name: "mallory"})
	if err := c.Update(ctx, &rb); err != nil {
		t.Fatal(err)
	}
	if _, err := id.Ensure(ctx, tenantA); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: tenantA, Name: "incident-check"}, &rb); err != nil {
		t.Fatal(err)
	}
	if len(rb.Subjects) != 2 || rb.Subjects[1].Name != "krateo:incident-analysis:tenant-a" {
		t.Errorf("drift not corrected: %+v", rb.Subjects)
	}
}

func TestEnsureReplacesABindingToAnotherRole(t *testing.T) {
	ctx := context.Background()
	id, c := identityEnv(t, testTenancy, nsObj(tenantA), &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "incident-check", Namespace: tenantA},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "view"},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "incident-check-ns-tenant-a", Namespace: checksNamespace}},
	})
	if _, err := id.Ensure(ctx, tenantA); err != nil {
		t.Fatal(err)
	}
	var rb rbacv1.RoleBinding
	if err := c.Get(ctx, types.NamespacedName{Namespace: tenantA, Name: "incident-check"}, &rb); err != nil {
		t.Fatal(err)
	}
	if rb.RoleRef.Name != "incident-provider-check-reader-ns" {
		t.Errorf("the binding still names %s", rb.RoleRef.Name)
	}
}

func TestEnsureWithoutATenantRoleCreatesNothing(t *testing.T) {
	id, c := identityEnv(t, testTenancy, nsObj(tenantA))
	id.Role = ""
	if _, err := id.Ensure(context.Background(), tenantA); err == nil {
		t.Fatal("tenant checks cannot run without a tenant role: want an error, never a fallback")
	}
	var sas corev1.ServiceAccountList
	if err := c.List(context.Background(), &sas); err != nil || len(sas.Items) != 0 {
		t.Errorf("no service account may be made: %v %v", sas.Items, err)
	}
}

func TestSweepDeletesIdentitiesNobodyNeeds(t *testing.T) {
	ctx := context.Background()
	now := t0.Add(100 * time.Hour)
	tn := testTenancy
	tn.Grace = 24 * time.Hour
	liveInc := tenantIncident("tenant-live")
	liveInc.Name = "live"
	closedInc := tenantIncident("tenant-closed", func(i *v1alpha1.Incident) { i.Status.State = v1alpha1.StateClosed })
	closedInc.Name = "closed"
	id, c := identityEnv(t, tn, nsObj("tenant-live"), nsObj("tenant-closed"), nsObj("tenant-fresh"),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "tenant-term", DeletionTimestamp: &metav1.Time{Time: now}, Finalizers: []string{"x"}}},
		liveInc, closedInc)
	for _, ns := range []string{"tenant-live", "tenant-closed", "tenant-fresh", "tenant-term", "tenant-gone"} {
		if _, err := id.Ensure(ctx, ns); err != nil {
			t.Fatalf("%s: %v", ns, err)
		}
	}
	// The identities of tenant-gone's namespace: its Namespace never existed in this fake, so its
	// binding went with it; only the service account remains.
	age := func(name string, at time.Time) {
		var sa corev1.ServiceAccount
		if err := c.Get(ctx, types.NamespacedName{Namespace: checksNamespace, Name: ServiceAccountName(name)}, &sa); err != nil {
			t.Fatal(err)
		}
		sa.CreationTimestamp = metav1.NewTime(at)
		if err := c.Update(ctx, &sa); err != nil {
			t.Fatal(err)
		}
	}
	old, recent := now.Add(-48*time.Hour), now.Add(-time.Hour)
	for _, ns := range []string{"tenant-live", "tenant-closed", "tenant-term", "tenant-gone"} {
		age(ns, old)
	}
	age("tenant-fresh", recent)

	sw := NewSweeper(id, time.Minute, logging.NewNopLogger())
	sw.Now = func() time.Time { return now }
	if err := sw.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	has := func(ns string) (sa, rb bool) {
		var s corev1.ServiceAccount
		sa = c.Get(ctx, types.NamespacedName{Namespace: checksNamespace, Name: ServiceAccountName(ns)}, &s) == nil
		var b rbacv1.RoleBinding
		rb = c.Get(ctx, types.NamespacedName{Namespace: ns, Name: "incident-check"}, &b) == nil
		return
	}
	for ns, keep := range map[string]bool{"tenant-live": true, "tenant-fresh": true, "tenant-closed": false, "tenant-term": false, "tenant-gone": false} {
		sa, rb := has(ns)
		if keep && !(sa && rb) {
			t.Errorf("%s must keep its identity: sa=%v rb=%v", ns, sa, rb)
		}
		if !keep && (sa || rb) {
			t.Errorf("%s must lose its identity: sa=%v rb=%v", ns, sa, rb)
		}
	}
	// Recreated on demand.
	if _, err := id.Ensure(ctx, "tenant-closed"); err != nil {
		t.Fatal(err)
	}
	if sa, rb := has("tenant-closed"); !sa || !rb {
		t.Error("Ensure must recreate a swept identity")
	}
}

func TestSweepKeepsAnIdentityWithinTheGracePeriodOfItsLastLiveIncident(t *testing.T) {
	ctx := context.Background()
	now := t0.Add(100 * time.Hour)
	inc := tenantIncident(tenantA)
	id, c := identityEnv(t, testTenancy, nsObj(tenantA), inc)
	if _, err := id.Ensure(ctx, tenantA); err != nil {
		t.Fatal(err)
	}
	var sa corev1.ServiceAccount
	_ = c.Get(ctx, types.NamespacedName{Namespace: checksNamespace, Name: ServiceAccountName(tenantA)}, &sa)
	sa.CreationTimestamp = metav1.NewTime(now.Add(-72 * time.Hour))
	_ = c.Update(ctx, &sa)

	sw := NewSweeper(id, time.Minute, logging.NewNopLogger())
	sw.Now = func() time.Time { return now }
	if err := sw.Sweep(ctx); err != nil { // live: seen now
		t.Fatal(err)
	}
	inc.Status.State = v1alpha1.StateResolved
	if err := c.Update(ctx, inc); err != nil {
		t.Fatal(err)
	}
	sw.Now = func() time.Time { return now.Add(23 * time.Hour) }
	if err := sw.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: tenantA, Name: "incident-check"}, &rbacv1.RoleBinding{}); err != nil {
		t.Errorf("kept inside the grace period: %v", err)
	}
	sw.Now = func() time.Time { return now.Add(25 * time.Hour) }
	if err := sw.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Namespace: tenantA, Name: "incident-check"}, &rbacv1.RoleBinding{}); !apierrors.IsNotFound(err) {
		t.Errorf("swept after the grace period, got %v", err)
	}
}

// tenantApply is an IncidentApply in tenant namespace tenant-a.
func tenantApply(created time.Time, opts ...func(*v1alpha1.IncidentApply)) *v1alpha1.IncidentApply {
	return newApply("cd-apply-1", created, append([]func(*v1alpha1.IncidentApply){func(ia *v1alpha1.IncidentApply) { ia.Namespace = tenantA }}, opts...)...)
}

// A tenant IncidentApply keeps the exit code and the state; the output goes to a ConfigMap of the
// records namespace and the object carries only its name. A platform one is unchanged.
func TestTenantApplyOutputGoesToAPlatformRecord(t *testing.T) {
	ctx := context.Background()
	started := policyAt.Add(time.Hour)
	now := started.Add(30 * time.Second)
	for _, tc := range []struct {
		name       string
		ia         *v1alpha1.IncidentApply
		inc        *v1alpha1.Incident
		wantRecord bool
	}{
		{"tenant", tenantApply(started.Add(-time.Second)), tenantIncident(tenantA), true},
		{"platform", newApply("cd-apply-1", started.Add(-time.Second)), newIncident(v1alpha1.StateOpen), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ia := tc.ia
			ia.Status.Phase = v1alpha1.ApplyRunning
			ia.Status.StartedAt = ptr.To(metav1.NewTime(started))
			env := newApplyEnv(t, tc.inc, ia, finishedPod(ia, started, 0))
			e := env.external(now)
			env.get(t, ia, ia.Namespace, ia.Name)
			if _, err := e.Observe(ctx, ia); err != nil {
				t.Fatal(err)
			}
			if err := e.Update(ctx, ia); err != nil {
				t.Fatal(err)
			}
			var got v1alpha1.IncidentApply
			env.get(t, &got, ia.Namespace, ia.Name)
			if got.Status.Phase != v1alpha1.ApplySucceeded || got.Status.ExitCode == nil || *got.Status.ExitCode != 0 {
				t.Errorf("the state and exit code stay on the object: %+v", got.Status)
			}
			var inc v1alpha1.Incident
			env.get(t, &inc, tc.inc.Namespace, tc.inc.Name)
			if inc.Status.State != v1alpha1.StateVerifying {
				t.Errorf("a tenant incident's apply moves it to Verifying like any other: %s", inc.Status.State)
			}
			var cm corev1.ConfigMap
			err := env.kube.Get(ctx, types.NamespacedName{Namespace: "krateo-system", Name: recordName(ia)}, &cm)
			if !tc.wantRecord {
				if got.Status.Output == "" || got.Status.OutputRef != "" || !apierrors.IsNotFound(err) {
					t.Errorf("a platform object keeps its output and writes no record: %+v, record err %v", got.Status, err)
				}
				return
			}
			if got.Status.Output != "" {
				t.Errorf("a tenant object must carry no output: %q", got.Status.Output)
			}
			if got.Status.OutputRef != recordName(ia) {
				t.Errorf("outputRef = %q, want %q", got.Status.OutputRef, recordName(ia))
			}
			if err != nil || cm.Data["output"] != "deployment.apps/worker patched\n" {
				t.Errorf("the record must hold the output: %v %+v", err, cm.Data)
			}
			for _, ev := range env.events.events {
				if strings.Contains(ev.msg, "patched") {
					t.Errorf("an Event of a tenant object carries output: %q", ev.msg)
				}
			}
		})
	}
}

func TestTenantApplyRecordGoesWithTheObject(t *testing.T) {
	ctx := context.Background()
	finished := policyAt.Add(time.Hour)
	ia := tenantApply(finished.Add(-time.Minute), func(ia *v1alpha1.IncidentApply) {
		ia.Status.Phase = v1alpha1.ApplySucceeded
		ia.Status.FinishedAt = ptr.To(metav1.NewTime(finished))
		ia.Status.OutputRef = "incident-apply-output-x"
	})
	rec := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "krateo-system", Name: recordName(ia)}, Data: map[string]string{"output": "x"}}
	env := newApplyEnv(t, ia.DeepCopy(), rec)
	e := env.external(finished.Add(applyCfg.TTL))
	got := &v1alpha1.IncidentApply{}
	env.get(t, got, ia.Namespace, ia.Name)
	if _, err := e.Observe(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := e.Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	if err := env.kube.Get(ctx, client.ObjectKeyFromObject(rec), &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Errorf("the record must be deleted with the object at its TTL, got %v", err)
	}
	// Deleting the object by hand removes it too.
	env2 := newApplyEnv(t, ia.DeepCopy(), rec.DeepCopy())
	if err := env2.external(finished).Delete(ctx, ia); err != nil {
		t.Fatal(err)
	}
	if err := env2.kube.Get(ctx, client.ObjectKeyFromObject(rec), &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Errorf("Delete must remove the record, got %v", err)
	}
}

func TestTenantApplyWithoutARecordsNamespaceDropsTheOutput(t *testing.T) {
	ctx := context.Background()
	started := policyAt.Add(time.Hour)
	ia := tenantApply(started.Add(-time.Second), func(ia *v1alpha1.IncidentApply) {
		ia.Status.Phase = v1alpha1.ApplyRunning
		ia.Status.StartedAt = ptr.To(metav1.NewTime(started))
	})
	env := newApplyEnv(t, tenantIncident(tenantA), ia, finishedPod(ia, started, 0))
	e := env.external(started.Add(30 * time.Second))
	e.cfg.RecordsNamespace = ""
	env.get(t, ia, ia.Namespace, ia.Name)
	if _, err := e.Observe(ctx, ia); err != nil {
		t.Fatal(err)
	}
	if ia.Status.Output != "" || ia.Status.OutputRef != "" || e.plan.record != nil {
		t.Errorf("no output may be kept on the tenant object: %+v", ia.Status)
	}
}

// A tenant incident's apply comes from spec.confinedHowToFix; legacy scripts are refused.
func TestTenantApplyReadsTheConfinedApplyOnly(t *testing.T) {
	ctx := context.Background()
	now := policyAt.Add(time.Hour)
	valid := now.Add(24 * time.Hour)

	ia := tenantApply(now)
	env := newApplyEnv(t, tenantIncident(tenantA), ia, credentials(t, "alice", "alice", valid))
	e := env.external(now)
	if _, err := e.Observe(ctx, ia); err != nil {
		t.Fatal(err)
	}
	if e.plan.start == nil || e.plan.start.script != "true" {
		t.Fatalf("a tenant apply must run spec.confinedHowToFix.apply, got %+v (status %+v)", e.plan.start, ia.Status)
	}

	legacy := tenantIncident(tenantA, func(i *v1alpha1.Incident) {
		i.Spec.ConfinedHowToFix, i.Status.HowToFix = nil, &v1alpha1.HowToFix{Apply: "kubectl get nodes"}
	})
	ia = tenantApply(now)
	env = newApplyEnv(t, legacy, ia, credentials(t, "alice", "alice", valid))
	if _, err := env.external(now).Observe(ctx, ia); err != nil {
		t.Fatal(err)
	}
	if ia.Status.Phase != v1alpha1.ApplyRejected || !strings.Contains(ia.Status.Message, "status.howToFix") {
		t.Errorf("legacy scripts in a tenant namespace must be rejected, got %+v", ia.Status)
	}
}

// A missing or non-denying admission policy or binding means no tenant identity is made.
func TestEnsureFailsClosedWithoutTheAdmissionPolicy(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		break_ func(client.Client)
		want   string
	}{
		{"no binding", func(c client.Client) {
			_ = c.Delete(ctx, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: testPolicy}})
		}, "ValidatingAdmissionPolicyBinding"},
		{"no policy", func(c client.Client) {
			_ = c.Delete(ctx, &admissionregistrationv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: testPolicy}})
		}, "ValidatingAdmissionPolicy "},
		{"a binding that only audits", func(c client.Client) {
			var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
			_ = c.Get(ctx, types.NamespacedName{Name: testPolicy}, &b)
			b.Spec.ValidationActions = []admissionregistrationv1.ValidationAction{admissionregistrationv1.Audit}
			_ = c.Update(ctx, &b)
		}, "does not deny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, c := identityEnv(t, testTenancy, nsObj(tenantA))
			if p := id.PolicyProblem(ctx, true); p != "" {
				t.Fatalf("baseline: %s", p)
			}
			tc.break_(c)
			if p := id.PolicyProblem(ctx, true); !strings.Contains(p, tc.want) {
				t.Errorf("problem = %q, want it to mention %q", p, tc.want)
			}
			if _, err := id.Ensure(ctx, tenantA); err == nil {
				t.Fatal("Ensure made an identity without the admission policy")
			}
			var sas corev1.ServiceAccountList
			_ = c.List(ctx, &sas)
			if len(sas.Items) != 0 {
				t.Errorf("a service account was made: %v", sas.Items)
			}
		})
	}
	// The cache is short and never used by Ensure: a policy that comes back is seen at once.
	id, c := identityEnv(t, testTenancy, nsObj(tenantA))
	_ = c.Delete(ctx, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: testPolicy}})
	if _, err := id.Ensure(ctx, tenantA); err == nil {
		t.Fatal("want an error")
	}
}

// A tenant incident with confined scripts and no admission policy: ScriptsRefused True with reason
// AdmissionPolicyMissing, an Event-worthy change, and no check is due.
func TestTenantIncidentWithoutThePolicyRunsNothing(t *testing.T) {
	ctx := context.Background()
	id, c := identityEnv(t, testTenancy, nsObj(tenantA))
	_ = c.Delete(ctx, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: testPolicy}})
	inc := tenantIncident(tenantA)
	k := newKube()
	e := newExternal(k, t0.Add(10*time.Minute))
	e.cfg.Tenancy, e.pods.Tenancy, e.identity = testTenancy, testTenancy, id
	if _, err := e.Observe(ctx, inc); err != nil {
		t.Fatal(err)
	}
	cond := inc.GetCondition(v1alpha1.TypeScriptsRefused)
	if cond.Status != metav1.ConditionTrue || cond.Reason != v1alpha1.ReasonAdmissionPolicyMissing || !strings.Contains(cond.Message, "ValidatingAdmissionPolicyBinding") {
		t.Errorf("condition = %+v", cond)
	}
	if e.plan.due || e.plan.probe {
		t.Errorf("no check or probe may be due: due=%v probe=%v", e.plan.due, e.plan.probe)
	}
	if len(e.plan.changes) == 0 {
		t.Error("the refusal must be announced (an Event)")
	}
	// The policy returns: the refusal is lifted and the check is due.
	if err := c.Create(ctx, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: testPolicy},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: testPolicy,
			ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}}}); err != nil {
		t.Fatal(err)
	}
	id.PolicyProblem(ctx, true)
	e2 := newExternal(newKube(), t0.Add(10*time.Minute))
	e2.cfg.Tenancy, e2.pods.Tenancy, e2.identity = testTenancy, testTenancy, id
	if _, err := e2.Observe(ctx, inc); err != nil {
		t.Fatal(err)
	}
	if c := inc.GetCondition(v1alpha1.TypeScriptsRefused); c.Status != metav1.ConditionFalse {
		t.Errorf("want the refusal lifted, got %+v", c)
	}
	if !e2.plan.due {
		t.Error("the check must be due again")
	}
}

// The race: a check started under one identity generation and the identity was swept and
// recreated before its result was read. Its all-403 output is not recorded; the run is dropped
// and runs again. A result under the current generation is recorded.
func TestARunAcrossASweptIdentityIsNotRecorded(t *testing.T) {
	ctx := context.Background()
	const forbidden = "own-configmap rc=1 forbidden=1"
	id, c := identityEnv(t, testTenancy, nsObj(tenantA))
	// The fake client assigns no UIDs: give each created object one, as the API server would.
	ensure := func() (string, error) {
		if _, err := id.Ensure(ctx, tenantA); err != nil {
			return "", err
		}
		var sa corev1.ServiceAccount
		var rb rbacv1.RoleBinding
		_ = c.Get(ctx, types.NamespacedName{Namespace: checksNamespace, Name: ServiceAccountName(tenantA)}, &sa)
		_ = c.Get(ctx, types.NamespacedName{Namespace: tenantA, Name: BindingName}, &rb)
		if sa.UID == "" {
			sa.UID = types.UID(fmt.Sprintf("sa-%d", time.Now().UnixNano()))
			_ = c.Update(ctx, &sa)
		}
		if rb.UID == "" {
			rb.UID = types.UID(fmt.Sprintf("rb-%d", time.Now().UnixNano()))
			_ = c.Update(ctx, &rb)
		}
		return id.Generation(ctx, tenantA)
	}
	gen1, err := ensure()
	if err != nil {
		t.Fatal(err)
	}
	finished := func(inc *v1alpha1.Incident, gen string) corev1.Pod {
		p := checkPod(inc, v1alpha1.ScriptPrecondition, t0, exit(42), t0.Add(5*time.Second))
		p.Annotations[annotationIdentity] = gen
		p.Status.ContainerStatuses[0].State.Terminated.Message = forbidden
		return p
	}
	observe := func(p corev1.Pod) (*v1alpha1.Incident, *external) {
		inc := tenantIncident(tenantA)
		e := newExternal(newKube(p), t0.Add(10*time.Minute))
		e.cfg.Tenancy, e.pods.Tenancy, e.identity = testTenancy, testTenancy, id
		if _, err := e.Observe(ctx, inc); err != nil {
			t.Fatal(err)
		}
		return inc, e
	}

	// Same generation: recorded.
	inc, _ := observe(finished(tenantIncident(tenantA), gen1))
	if lc := inc.Status.LastChecks; lc == nil || lc.Precondition == nil || lc.Precondition.Output != outputNotStored {
		t.Fatalf("a run under the current identity must be recorded, without what it printed, got %+v", lc)
	}

	// The sweeper deletes the identity; the next check recreates it: new UIDs.
	sw := NewSweeper(id, time.Minute, logging.NewNopLogger())
	sw.Now = func() time.Time { return t0.Add(1000 * time.Hour) }
	if err := sw.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := id.Generation(ctx, tenantA); err == nil {
		t.Fatal("the identity should be swept")
	}
	// Pod finished while the identity was gone: not recorded.
	inc, e := observe(finished(tenantIncident(tenantA), gen1))
	if lc := inc.Status.LastChecks; lc != nil && lc.Precondition != nil {
		t.Errorf("a run across a swept identity was recorded: %+v", lc.Precondition)
	}
	if len(e.plan.stale) != 1 {
		t.Errorf("the pod must be deleted so the check runs again, stale=%d", len(e.plan.stale))
	}
	// Recreated: a new generation. The old run still is not recorded; a pod without a generation neither.
	gen2, err := ensure()
	if err != nil || gen2 == gen1 {
		t.Fatalf("a recreated identity must have a new generation: %q %q %v", gen1, gen2, err)
	}
	inc, _ = observe(finished(tenantIncident(tenantA), gen1))
	if lc := inc.Status.LastChecks; lc != nil && lc.Precondition != nil {
		t.Errorf("a run under the old generation was recorded: %+v", lc.Precondition)
	}
	inc, _ = observe(finished(tenantIncident(tenantA), ""))
	if lc := inc.Status.LastChecks; lc != nil && lc.Precondition != nil {
		t.Errorf("a run with no identity generation was recorded: %+v", lc.Precondition)
	}
	inc, _ = observe(finished(tenantIncident(tenantA), gen2))
	if lc := inc.Status.LastChecks; lc == nil || lc.Precondition == nil {
		t.Error("a run under the recreated identity must be recorded")
	}
}

// testPolicyObjects is a policy and binding shaped as the chart renders them (and the API server
// defaults them).
func testPolicyObjects() (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
	fail, equiv, all := admissionregistrationv1.Fail, admissionregistrationv1.Equivalent, admissionregistrationv1.AllScopes
	p := &admissionregistrationv1.ValidatingAdmissionPolicy{ObjectMeta: metav1.ObjectMeta{Name: testPolicy},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: &fail,
			MatchConstraints: &admissionregistrationv1.MatchResources{
				MatchPolicy: &equiv,
				ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{RuleWithOperations: admissionregistrationv1.RuleWithOperations{
					Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE", "DELETE"},
					Rule: admissionregistrationv1.Rule{APIGroups: []string{"rbac.authorization.k8s.io"}, APIVersions: []string{"*"},
						Resources: []string{"rolebindings"}, Scope: &all}}}},
				NamespaceSelector: &metav1.LabelSelector{}, ObjectSelector: &metav1.LabelSelector{},
			},
			MatchConditions: []admissionregistrationv1.MatchCondition{{Name: "c", Expression: "request.userInfo.username == 'x'"}},
			Variables:       []admissionregistrationv1.Variable{{Name: "rb", Expression: "object"}},
			Validations: []admissionregistrationv1.Validation{
				{Expression: "variables.rb.metadata.name == 'incident-check'", Message: "m"}},
		}}
	b := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{ObjectMeta: metav1.ObjectMeta{Name: testPolicy},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: testPolicy,
			ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}}}
	return p, b
}

// An edited policy or binding is as bad as a missing one: the controller refuses tenant runs with
// AdmissionPolicyDrifted, makes no identity, and accepts the policy again once it is put back.
func TestEnsureFailsClosedOnADriftedAdmissionPolicy(t *testing.T) {
	ctx := context.Background()
	editPolicy := func(f func(*admissionregistrationv1.ValidatingAdmissionPolicy)) func(client.Client) {
		return func(c client.Client) {
			var p admissionregistrationv1.ValidatingAdmissionPolicy
			_ = c.Get(ctx, types.NamespacedName{Name: testPolicy}, &p)
			f(&p)
			if err := c.Update(ctx, &p); err != nil {
				t.Fatal(err)
			}
		}
	}
	ignore := admissionregistrationv1.Ignore
	cases := []struct {
		name string
		edit func(client.Client)
	}{
		{"a validation made to allow everything", editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) { p.Spec.Validations[0].Expression = "true" })},
		{"failurePolicy Ignore", editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) { p.Spec.FailurePolicy = &ignore })},
		{"the controller's match condition changed", editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) {
			p.Spec.MatchConditions[0].Expression = "false"
		})},
		{"a validation removed", editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) { p.Spec.Validations = nil })},
		{"rolebindings no longer matched", editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) {
			p.Spec.MatchConstraints.ResourceRules[0].Resources = []string{"nothings"}
		})},
		{"a namespace excluded", editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) {
			p.Spec.MatchConstraints.NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}
		})},
		{"a binding that only warns besides denying", func(c client.Client) {
			var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
			_ = c.Get(ctx, types.NamespacedName{Name: testPolicy}, &b)
			b.Spec.ValidationActions = append(b.Spec.ValidationActions, admissionregistrationv1.Warn)
			_ = c.Update(ctx, &b)
		}},
		{"a binding scoped to a namespace selector", func(c client.Client) {
			var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
			_ = c.Get(ctx, types.NamespacedName{Name: testPolicy}, &b)
			b.Spec.MatchResources = &admissionregistrationv1.MatchResources{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}}
			_ = c.Update(ctx, &b)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, c := identityEnv(t, testTenancy, nsObj(tenantA))
			if r, m := id.PolicyState(ctx, true); r != "" || m != "" {
				t.Fatalf("baseline: %s %s", r, m)
			}
			tc.edit(c)
			r, m := id.PolicyState(ctx, true)
			if r != v1alpha1.ReasonAdmissionPolicyDrifted || !strings.Contains(m, "edited") && !strings.Contains(m, "does not deny") {
				t.Fatalf("state = %s %q, want drifted", r, m)
			}
			if _, err := id.Ensure(ctx, tenantA); err == nil {
				t.Fatal("Ensure made an identity under a drifted policy")
			}
			var sas corev1.ServiceAccountList
			_ = c.List(ctx, &sas)
			if len(sas.Items) != 0 {
				t.Errorf("a service account was made: %v", sas.Items)
			}
		})
	}
	t.Run("put back, it is accepted again", func(t *testing.T) {
		id, c := identityEnv(t, testTenancy, nsObj(tenantA))
		editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) { p.Spec.Validations[0].Expression = "true" })(c)
		if _, err := id.Ensure(ctx, tenantA); err == nil {
			t.Fatal("want a refusal")
		}
		editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) {
			p.Spec.Validations[0].Expression = "variables.rb.metadata.name == 'incident-check'"
		})(c)
		if _, err := id.Ensure(ctx, tenantA); err != nil {
			t.Fatalf("the restored policy was refused: %v", err)
		}
	})
	t.Run("no fingerprint configured fails closed", func(t *testing.T) {
		id, _ := identityEnv(t, testTenancy, nsObj(tenantA))
		id.WantPolicyHash = ""
		if _, err := id.Ensure(ctx, tenantA); err == nil {
			t.Fatal("an unverifiable policy was accepted")
		}
	})
	t.Run("the incident says so", func(t *testing.T) {
		id, c := identityEnv(t, testTenancy, nsObj(tenantA))
		editPolicy(func(p *admissionregistrationv1.ValidatingAdmissionPolicy) { p.Spec.Validations[0].Expression = "true" })(c)
		inc := tenantIncident(tenantA)
		e := newExternal(newKube(), t0.Add(10*time.Minute))
		e.cfg.Tenancy, e.pods.Tenancy, e.identity = testTenancy, testTenancy, id
		if _, err := e.Observe(ctx, inc); err != nil {
			t.Fatal(err)
		}
		cond := inc.GetCondition(v1alpha1.TypeScriptsRefused)
		if cond.Status != metav1.ConditionTrue || cond.Reason != v1alpha1.ReasonAdmissionPolicyDrifted {
			t.Errorf("condition = %+v", cond)
		}
		if e.plan.due || e.plan.probe {
			t.Error("no check may be due")
		}
	})
}
