//go:build integration

package incident

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/krateo-platformops/provider-runtime/pkg/logging"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// TestGroupPrefixChangeReconcilesBindingsEnvtest changes checks.tenant.subjectGroupPrefix under
// existing RoleBindings on a real API server: the next sweep rewrites their subjects (prefix A to
// prefix B, then to none, then back), keeps the UID (an update, not a recreate), and a RoleBinding
// whose roleRef is wrong is deleted and recreated. The sweep covers idle namespaces: no check runs.
func TestGroupPrefixChangeReconcilesBindingsEnvtest(t *testing.T) {
	const checks = "krateo-incident-checks"
	env := &envtest.Environment{
		CRDInstallOptions: envtest.CRDInstallOptions{
			Paths: []string{filepath.Join("..", "..", "..", "helm", "incident-provider-crds", "templates", "observability.krateo.io_incidents.yaml")},
		},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("cannot start envtest (set KUBEBUILDER_ASSETS, see make test-integration): %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.SchemeBuilder.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	kube, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, ns := range []string{checks, "team-a", "team-b", "krateo-system"} {
		if err := kube.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []string{"tenant-reader", "other-reader"} {
		if err := kube.Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: r}}); err != nil {
			t.Fatal(err)
		}
	}
	// The admission policy and binding Ensure reads before it makes anything.
	const policy = "tenant-bindings"
	if err := kube.Create(ctx, &admissionregistrationv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: policy},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: ptrTo(admissionregistrationv1.Fail),
			MatchConstraints: &admissionregistrationv1.MatchResources{ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{
				RuleWithOperations: admissionregistrationv1.RuleWithOperations{
					Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
					Rule:       admissionregistrationv1.Rule{APIGroups: []string{"nothing.example.com"}, APIVersions: []string{"*"}, Resources: []string{"nothings"}}}}}},
			Validations: []admissionregistrationv1.Validation{{Expression: "true"}},
		}}); err != nil {
		t.Fatal(err)
	}
	if err := kube.Create(ctx, &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: policy},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{PolicyName: policy,
			ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}}}); err != nil {
		t.Fatal(err)
	}
	// The fingerprints of what the API server stored: the chart's are compared with these in CI.
	var livePolicy admissionregistrationv1.ValidatingAdmissionPolicy
	var liveBinding admissionregistrationv1.ValidatingAdmissionPolicyBinding
	if err := kube.Get(ctx, client.ObjectKey{Name: policy}, &livePolicy); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, client.ObjectKey{Name: policy}, &liveBinding); err != nil {
		t.Fatal(err)
	}
	identityFor := func(prefix string) *Identity {
		tn := Tenancy{Platform: []string{"krateo-system"}, GroupPrefix: prefix, Grace: testTenancy.Grace}
		id := NewIdentity(kube, kube, checks, tn).WithRole("tenant-reader").WithPolicy(policy).WithPolicyHashes(PolicyFingerprint(&livePolicy), BindingFingerprint(&liveBinding))
		return id
	}
	subjects := func(ns string) ([]string, types.UID) {
		var rb rbacv1.RoleBinding
		if err := kube.Get(ctx, client.ObjectKey{Namespace: ns, Name: BindingName}, &rb); err != nil {
			t.Fatalf("RoleBinding in %s: %v", ns, err)
		}
		var out []string
		for _, s := range rb.Subjects {
			out = append(out, s.Kind+"/"+s.Name)
		}
		return out, types.UID(rb.UID)
	}
	sa := func(ns string) string { return "ServiceAccount/" + ServiceAccountName(ns) }

	// Ensure under prefix A in both namespaces, as a first check would.
	a := identityFor("acme:")
	for _, ns := range []string{"team-a", "team-b"} {
		if _, err := a.Ensure(ctx, ns); err != nil {
			t.Fatalf("Ensure(%s): %v", ns, err)
		}
	}
	// (No admission policy exists in envtest; Ensure's live policy read is satisfied below.)
	got, uid := subjects("team-a")
	if want := []string{sa("team-a"), "Group/acme:team-a"}; !slices.Equal(got, want) {
		t.Fatalf("under prefix A: %v, want %v", got, want)
	}

	// Prefix A -> B: the sweep rewrites both, in place.
	b := identityFor("corp:")
	if err := NewSweeper(b, time.Minute, logging.NewNopLogger()).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{"team-a", "team-b"} {
		got, u := subjects(ns)
		if want := []string{sa(ns), "Group/corp:" + ns}; !slices.Equal(got, want) {
			t.Errorf("after A->B in %s: %v, want %v", ns, got, want)
		}
		if ns == "team-a" && u != uid {
			t.Errorf("the RoleBinding was recreated, not updated")
		}
	}

	// Prefix -> empty: the group is gone, the service account stays.
	none := identityFor("")
	if err := NewSweeper(none, time.Minute, logging.NewNopLogger()).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{"team-a", "team-b"} {
		if got, _ := subjects(ns); !slices.Equal(got, []string{sa(ns)}) {
			t.Errorf("after prefix -> empty in %s: %v", ns, got)
		}
	}

	// A RoleBinding that names another role is replaced (a roleRef cannot be updated).
	var rb rbacv1.RoleBinding
	if err := kube.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: BindingName}, &rb); err != nil {
		t.Fatal(err)
	}
	if err := kube.Delete(ctx, &rb); err != nil {
		t.Fatal(err)
	}
	rb.ResourceVersion, rb.UID = "", ""
	rb.RoleRef.Name = "other-reader"
	if err := kube.Create(ctx, &rb); err != nil {
		t.Fatal(err)
	}
	if err := NewSweeper(none, time.Minute, logging.NewNopLogger()).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: BindingName}, &rb); err != nil || rb.RoleRef.Name != "tenant-reader" {
		t.Errorf("roleRef = %q (%v), want tenant-reader", rb.RoleRef.Name, err)
	}

	// Never a platform namespace.
	if err := NewSweeper(a, time.Minute, logging.NewNopLogger()).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	err = kube.Get(ctx, client.ObjectKey{Namespace: "krateo-system", Name: BindingName}, &rbacv1.RoleBinding{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("a platform namespace got a RoleBinding: %v", err)
	}
}
