//go:build integration

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// aggregateLabel is what puts a ClusterRole into the tenant reader (krateo-capability-roles).
const aggregateLabel = "rbac.krateo.io/aggregate-to-tenant-reader"

// rendered are the documents the chart's template file renders, released as incident-provider in
// krateo-system. helm is required in CI (CI=true, which GitHub Actions sets); elsewhere its absence
// skips.
func rendered(t *testing.T, file string, args ...string) []string {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatal("helm is not on PATH in CI")
		}
		t.Skip("helm is not on PATH: the chart render did not run")
	}
	dst := filepath.Join(t.TempDir(), "incident-provider")
	if out, err := exec.Command("cp", "-R", filepath.Join("helm", "incident-provider"), dst).CombinedOutput(); err != nil {
		t.Fatalf("copy chart: %v: %s", err, out)
	}
	chart := filepath.Join(dst, "Chart.yaml")
	raw, err := os.ReadFile(chart)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(chart, bytes.ReplaceAll(raw, []byte("CHART_VERSION"), []byte("0.0.0")), 0o600); err != nil {
		t.Fatal(err)
	}
	args = append([]string{"template", "incident-provider", dst, "--namespace", "krateo-system", "--show-only", "templates/" + file}, args...)
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	return strings.Split(string(out), "\n---")
}

// renderedRoles are the ClusterRoles templates/user-roles.yaml renders, by name.
func renderedRoles(t *testing.T) map[string]*rbacv1.ClusterRole {
	t.Helper()
	roles := map[string]*rbacv1.ClusterRole{}
	for _, doc := range rendered(t, "user-roles.yaml") {
		role := &rbacv1.ClusterRole{}
		if err := yaml.Unmarshal([]byte(doc), role); err != nil {
			t.Fatalf("rendered document does not parse: %v\n%s", err, doc)
		}
		if role.Kind == "ClusterRole" {
			roles[role.Name] = role
		}
	}
	return roles
}

// TestATenantReadsItsOwnNamespacesIncidentsOnlyEnvtest asks a real API server what a tenant may
// do, as the tenant (impersonation), with the rules the chart really renders.
//
// The cluster's ClusterRole aggregation controller (kube-controller-manager) is not part of
// envtest, so the test does what it does: the stand-in for krateo-role-tenant-reader is given the
// rules of every rendered ClusterRole its selector (aggregateLabel=true) matches, and nothing
// else. A role without the label therefore grants nothing, as in a cluster. Each tenant gets a
// RoleBinding to it in its own namespace, never a ClusterRoleBinding.
func TestATenantReadsItsOwnNamespacesIncidentsOnlyEnvtest(t *testing.T) {
	roles := renderedRoles(t)
	selector := labels.SelectorFromSet(labels.Set{aggregateLabel: "true"})

	env := &envtest.Environment{ErrorIfCRDPathMissing: true,
		CRDDirectoryPaths: []string{filepath.Join("helm", "incident-provider-crds", "templates", "observability.krateo.io_incidents.yaml"),
			filepath.Join("helm", "incident-provider-crds", "templates", "observability.krateo.io_incidentapplies.yaml")}}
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
	ctx := context.Background()
	admin, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// the aggregated role
	reader := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "krateo-role-tenant-reader"}}
	for _, r := range roles {
		if selector.Matches(labels.Set(r.Labels)) {
			reader.Rules = append(reader.Rules, r.Rules...)
		}
	}
	must(admin.Create(ctx, reader))

	// two tenants, each bound in its own namespace only
	for _, tenant := range []string{"team-a", "team-b"} {
		must(admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: tenant}}))
		must(admin.Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "krateo-tenant-reader", Namespace: tenant},
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: reader.Name},
			Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: tenant}}}))
		must(admin.Create(ctx, &v1alpha1.Incident{ObjectMeta: metav1.ObjectMeta{Name: "inc-" + tenant, Namespace: tenant},
			Spec: v1alpha1.IncidentSpec{AlertRef: v1alpha1.AlertRef{Name: "down", Namespace: tenant}, Trigger: v1alpha1.TriggerAlert}}))
	}

	as := func(user string) client.Client {
		impersonated := rest.CopyConfig(cfg)
		impersonated.Impersonate = rest.ImpersonationConfig{UserName: user}
		c, err := client.New(impersonated, client.Options{Scheme: scheme})
		must(err)
		return c
	}
	denied := func(err error) bool { return apierrors.IsForbidden(err) }

	for _, tenant := range []string{"team-a", "team-b"} {
		other := map[string]string{"team-a": "team-b", "team-b": "team-a"}[tenant]
		c := as(tenant)

		// its own namespace: reads, lists, nothing else
		var own v1alpha1.IncidentList
		must(c.List(ctx, &own, client.InNamespace(tenant)))
		if len(own.Items) != 1 || own.Items[0].Name != "inc-"+tenant {
			t.Errorf("%s lists %d incidents in its own namespace, want its one", tenant, len(own.Items))
		}
		if err := c.Get(ctx, client.ObjectKey{Namespace: tenant, Name: "inc-" + tenant}, &v1alpha1.Incident{}); err != nil {
			t.Errorf("%s cannot get its own incident: %v", tenant, err)
		}
		if err := c.Delete(ctx, &v1alpha1.Incident{ObjectMeta: metav1.ObjectMeta{Name: "inc-" + tenant, Namespace: tenant}}); !denied(err) {
			t.Errorf("%s may delete its own incident: %v", tenant, err)
		}
		if err := c.Patch(ctx, &v1alpha1.Incident{ObjectMeta: metav1.ObjectMeta{Name: "inc-" + tenant, Namespace: tenant}},
			client.RawPatch("application/merge-patch+json", []byte(`{"spec":{"closed":true}}`))); !denied(err) {
			t.Errorf("%s may close its own incident: %v", tenant, err)
		}
		if err := c.Create(ctx, &v1alpha1.IncidentApply{ObjectMeta: metav1.ObjectMeta{Name: "run", Namespace: tenant},
			Spec: v1alpha1.IncidentApplySpec{IncidentRef: v1alpha1.IncidentRef{Name: "inc-" + tenant}}}); !denied(err) {
			t.Errorf("%s may run apply: %v", tenant, err)
		}

		// another tenant's namespace, and the cluster: nothing
		if err := c.List(ctx, &v1alpha1.IncidentList{}, client.InNamespace(other)); !denied(err) {
			t.Errorf("%s lists incidents in %s: %v", tenant, other, err)
		}
		if err := c.Get(ctx, client.ObjectKey{Namespace: other, Name: "inc-" + other}, &v1alpha1.Incident{}); !denied(err) {
			t.Errorf("%s reads %s's incident: %v", tenant, other, err)
		}
		if err := c.List(ctx, &v1alpha1.IncidentList{}); !denied(err) {
			t.Errorf("%s lists incidents cluster-wide: %v", tenant, err)
		}
		if err := c.List(ctx, &corev1.SecretList{}, client.InNamespace(tenant)); !denied(err) {
			t.Errorf("%s lists its own secrets: %v", tenant, err)
		}
	}

	// control: a user bound nowhere reads nothing, so the denials above come from the bindings
	if err := as("stranger").List(ctx, &v1alpha1.IncidentList{}, client.InNamespace("team-a")); !denied(err) {
		t.Errorf("an unbound user lists incidents: %v", err)
	}
	// the responder is never in the tenant reader
	if r := roles["krateo-incident-responder"]; r == nil || selector.Matches(labels.Set(r.Labels)) {
		t.Errorf("the responder aggregates into the tenant reader: %v", r)
	}
	if v := roles["krateo-incident-viewer"]; v == nil || !selector.Matches(labels.Set(v.Labels)) {
		t.Errorf("the viewer does not aggregate into the tenant reader: %v", v)
	}
}
