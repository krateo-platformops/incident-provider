//go:build integration

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/krateo-platformops/incident-provider/internal/controllers/checkreader"
)

const (
	readRole       = "incident-provider-check-reader"
	tenantReadRole = "incident-provider-check-reader-ns"
	readRoles      = "incident-provider-read-roles"
	controllerUser = "system:serviceaccount:krateo-system:incident-provider"
)

// testCRD is a namespaced kind of a group of its own.
func testCRD(plural, kind string) *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: plural + ".custom.example.io"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "custom.example.io", Scope: apiextensionsv1.NamespaceScoped,
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: plural, Singular: strings.ToLower(kind), Kind: kind, ListKind: kind + "List"},
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{Name: "v1", Served: true, Storage: true,
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{Type: "object"}}}},
		},
	}
}

// TestTheReadRolesPolicyEnvtest installs the policy the chart renders on a real API server, with the
// controller's rendered rights. What the program computes from that server's discovery passes, as
// the controller; anything else is refused, and an administrator's write is not looked at. Every
// write that is to be refused is a dry run: admission decides on it and nothing is ever stored.
func TestTheReadRolesPolicyEnvtest(t *testing.T) {
	var objs []*unstructured.Unstructured
	for _, file := range []string{"readroles.yaml", "rbac.yaml", "checks.yaml"} {
		for _, doc := range rendered(t, file, "--set", "checks.networkPolicy.enabled=false") {
			u := &unstructured.Unstructured{}
			if err := yaml.Unmarshal([]byte(doc), &u.Object); err != nil {
				t.Fatalf("%s does not parse: %v\n%s", file, err, doc)
			}
			switch u.GetKind() {
			case "ClusterRole", "ClusterRoleBinding", "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding":
				objs = append(objs, u)
			}
		}
	}

	env := &envtest.Environment{CRDs: []*apiextensionsv1.CustomResourceDefinition{testCRD("widgets", "Widget"), testCRD("secrets", "CustomSecret")}}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("cannot start envtest (set KUBEBUILDER_ASSETS, see make test-integration): %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	admin, err := client.New(cfg, client.Options{})
	must(err)
	for _, o := range objs {
		must(admin.Create(ctx, o))
	}
	as := rest.CopyConfig(cfg)
	as.Impersonate = rest.ImpersonationConfig{UserName: controllerUser}
	controller, err := client.New(as, client.Options{})
	must(err)
	get := func(name string) *rbacv1.ClusterRole {
		t.Helper()
		role := &rbacv1.ClusterRole{}
		must(admin.Get(ctx, client.ObjectKey{Name: name}, role))
		return role
	}
	// refusedBy says the policy, and nothing else, refused a write, with this message.
	refusedBy := func(err error, message string) bool {
		return apierrors.IsInvalid(err) && strings.Contains(err.Error(), readRoles) && strings.Contains(err.Error(), message)
	}
	rule := func(group, resource string, verbs ...string) rbacv1.PolicyRule {
		return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: []string{resource}, Verbs: verbs}
	}
	reads := []string{"get", "list", "watch"}

	// A policy takes effect a moment after it is created.
	active := false
	for end := time.Now().Add(time.Minute); !active && time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		role := get(readRole)
		role.Rules = []rbacv1.PolicyRule{rule("", "configmaps", "update")}
		active = refusedBy(controller.Update(ctx, role, client.DryRunAll), "only get, list and watch")
	}
	if !active {
		t.Fatal("the policy did not take effect within a minute")
	}

	// What the program writes, computed from this server.
	disco, err := discovery.NewDiscoveryClientForConfig(cfg)
	must(err)
	_, lists, err := disco.ServerGroupsAndResources()
	must(err)
	platform := checkreader.Rules(lists)
	tenant := append(checkreader.NamespacedRules(lists), checkreader.PodLogRule())
	custom := func(r rbacv1.PolicyRule) bool {
		return r.APIGroups[0] == "custom.example.io" && slices.Equal(r.Resources, []string{"widgets"})
	}
	if !slices.ContainsFunc(platform, custom) || !slices.ContainsFunc(tenant, custom) {
		t.Fatalf("the custom kinds are not in the rules as expected: %v", platform)
	}
	many := make([]rbacv1.PolicyRule, 0, 400)
	for g := range 400 {
		r := rbacv1.PolicyRule{APIGroups: []string{fmt.Sprintf("group-%03d.with-a-long-name.example.io", g)}, Verbs: reads}
		for i := range 15 {
			r.Resources = append(r.Resources, fmt.Sprintf("customresourcenumber%02ds", i))
		}
		many = append(many, r)
	}
	for _, tc := range []struct {
		name, role string
		rules      []rbacv1.PolicyRule
	}{
		{"the platform role from discovery", readRole, platform},
		{"the tenant role from discovery", tenantReadRole, tenant},
		{"400 more groups with 15 resources each", readRole, append(slices.Clone(platform), many...)},
		{"400 more groups with 15 resources each, tenant role", tenantReadRole, append(slices.Clone(many), tenant...)},
		{"back to the platform rules", readRole, platform},
		{"back to the tenant rules", tenantReadRole, tenant},
	} {
		t.Run("passes: "+tc.name, func(t *testing.T) {
			role := get(tc.role)
			role.Rules = tc.rules
			if err := controller.Update(ctx, role); err != nil {
				t.Fatal(err)
			}
			if got := get(tc.role).Rules; len(got) != len(tc.rules) {
				t.Errorf("stored %d rules, want %d", len(got), len(tc.rules))
			}
		})
	}

	add := func(r rbacv1.PolicyRule) func(*rbacv1.ClusterRole) {
		return func(role *rbacv1.ClusterRole) { role.Rules = append(role.Rules, r) }
	}
	const (
		onlyReads  = "grants only get, list and watch"
		namesGroup = "names every API group"
		namesRes   = "names every resource, and no Secrets and no subresource but pods/log"
		podLog     = "pods/log is granted only in the tenant read role"
		noURLs     = "no nonResourceURLs and no resourceNames"
		metadata   = "leaves the labels, annotations, owner references and finalizers"
	)
	named := rule("", "configmaps", reads...)
	named.ResourceNames = []string{"one"}
	mixed := rule("", "pods/log", "get")
	mixed.Resources = append(mixed.Resources, "pods")
	twoGroups := rule("", "pods/log", "get")
	twoGroups.APIGroups = append(twoGroups.APIGroups, "apps")
	for _, tc := range []struct {
		name    string
		role    string
		change  func(*rbacv1.ClusterRole)
		message string
	}{
		{"verb *", readRole, add(rule("", "configmaps", "*")), onlyReads},
		{"verb create", readRole, add(rule("", "configmaps", "create")), onlyReads},
		{"verb update", readRole, add(rule("", "configmaps", "update")), onlyReads},
		{"verb patch", readRole, add(rule("", "configmaps", "patch")), onlyReads},
		{"verb delete", readRole, add(rule("", "configmaps", "delete")), onlyReads},
		{"verb deletecollection", readRole, add(rule("", "configmaps", "deletecollection")), onlyReads},
		{"verb escalate", readRole, add(rule("rbac.authorization.k8s.io", "clusterroles", "escalate")), onlyReads},
		{"verb bind", readRole, add(rule("rbac.authorization.k8s.io", "clusterroles", "bind")), onlyReads},
		{"verb impersonate", readRole, add(rule("", "users", "impersonate")), onlyReads},
		{"a write verb beside the reads", readRole, add(rule("", "configmaps", "get", "list", "watch", "update")), onlyReads},
		{"group *", readRole, add(rule("*", "configmaps", reads...)), namesGroup},
		{"resource *", readRole, add(rule("apps", "*", reads...)), namesRes},
		{"resource */log", readRole, add(rule("", "*/log", "get")), namesRes},
		{"resource pods/*", readRole, add(rule("", "pods/*", "get")), namesRes},
		{"Secrets", readRole, add(rule("", "secrets", reads...)), namesRes},
		{"Secrets, tenant role", tenantReadRole, add(rule("", "secrets", reads...)), namesRes},
		{"secrets of another group", readRole, add(rule("custom.example.io", "secrets", reads...)), namesRes},
		{"nodes/proxy", readRole, add(rule("", "nodes/proxy", "get")), namesRes},
		{"nodes/log", readRole, add(rule("", "nodes/log", "get")), namesRes},
		{"services/proxy", readRole, add(rule("", "services/proxy", "get")), namesRes},
		{"pods/exec", tenantReadRole, add(rule("", "pods/exec", "get")), namesRes},
		{"pods/proxy", tenantReadRole, add(rule("", "pods/proxy", "get")), namesRes},
		{"pods/log in the platform role", readRole, add(rule("", "pods/log", "get")), podLog},
		{"pods/log with list", tenantReadRole, add(rule("", "pods/log", "get", "list")), podLog},
		{"pods/log beside another resource", tenantReadRole, add(mixed), podLog},
		{"pods/log beside another group", tenantReadRole, add(twoGroups), podLog},
		{"nonResourceURLs", readRole, add(rbacv1.PolicyRule{NonResourceURLs: []string{"/metrics"}, Verbs: []string{"get"}}), noURLs},
		{"resourceNames", readRole, add(named), noURLs},
		{"aggregationRule", readRole, func(r *rbacv1.ClusterRole) {
			r.AggregationRule = &rbacv1.AggregationRule{ClusterRoleSelectors: []metav1.LabelSelector{{MatchLabels: map[string]string{"example.io/none": "true"}}}}
		}, "has an aggregationRule, so the controller does not write it"},
		{"a label for an aggregated role", readRole, func(r *rbacv1.ClusterRole) { r.Labels["rbac.authorization.k8s.io/aggregate-to-view"] = "true" }, metadata},
		{"any other label", readRole, func(r *rbacv1.ClusterRole) { r.Labels["example.io/any"] = "true" }, metadata},
		{"a label taken away", readRole, func(r *rbacv1.ClusterRole) { delete(r.Labels, "app.kubernetes.io/name") }, metadata},
		{"an annotation", readRole, func(r *rbacv1.ClusterRole) { r.Annotations = map[string]string{"helm.sh/resource-policy": "keep"} }, metadata},
		{"a finalizer", readRole, func(r *rbacv1.ClusterRole) { r.Finalizers = []string{"example.io/hold"} }, metadata},
		{"an owner reference", readRole, func(r *rbacv1.ClusterRole) {
			r.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Namespace", Name: "default", UID: "00000000-0000-0000-0000-000000000001"}}
		}, metadata},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			role := get(tc.role)
			tc.change(role)
			if err := controller.Update(ctx, role.DeepCopy(), client.DryRunAll); !refusedBy(err, tc.message) {
				t.Errorf("as the controller: want a refusal by %s saying %q, got %v", readRoles, tc.message, err)
			}
			if err := admin.Update(ctx, role.DeepCopy(), client.DryRunAll); err != nil {
				t.Errorf("control: an administrator's same write must pass: %v", err)
			}
		})
	}

	// Another role: the controller's rights name only the two, so the right to write this one is
	// given here, for the policy to be asked at all.
	t.Run("refused: another ClusterRole", func(t *testing.T) {
		other := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "other"}}
		must(admin.Create(ctx, other))
		grant := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "writes-other"},
			Rules: []rbacv1.PolicyRule{rule("rbac.authorization.k8s.io", "clusterroles", "create", "update")}}
		must(admin.Create(ctx, grant))
		must(admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "writes-other"},
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "writes-other"},
			Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: controllerUser}}}))
		const message = "updates only the two read roles"
		var err error
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
			if err = controller.Update(ctx, other.DeepCopy(), client.DryRunAll); !apierrors.IsForbidden(err) {
				break // the right has reached the authorizer
			}
		}
		if !refusedBy(err, message) {
			t.Errorf("update: want a refusal by %s, got %v", readRoles, err)
		}
		if err := controller.Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "new"}}, client.DryRunAll); !apierrors.IsInvalid(err) && !apierrors.IsForbidden(err) || err == nil || !strings.Contains(err.Error(), readRoles) {
			t.Errorf("create: want a refusal by %s, got %v", readRoles, err)
		}
		must(admin.Delete(ctx, grant))
	})

	// The policy is not the controller's to change.
	for _, resource := range []string{"validatingadmissionpolicies", "validatingadmissionpolicybindings"} {
		for _, verb := range []string{"create", "update", "patch", "delete", "deletecollection"} {
			sar := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{User: controllerUser,
				Groups:             []string{"system:serviceaccounts", "system:serviceaccounts:krateo-system", "system:authenticated"},
				ResourceAttributes: &authorizationv1.ResourceAttributes{Group: "admissionregistration.k8s.io", Resource: resource, Verb: verb, Name: readRoles}}}
			must(admin.Create(ctx, sar))
			if sar.Status.Allowed {
				t.Errorf("the controller may %s %s", verb, resource)
			}
		}
	}
	control := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{User: controllerUser,
		ResourceAttributes: &authorizationv1.ResourceAttributes{Group: rbacv1.GroupName, Resource: "clusterroles", Verb: "update", Name: readRole}}}
	must(admin.Create(ctx, control))
	if !control.Status.Allowed {
		t.Error("control: the review does not see the right the controller has")
	}
}
