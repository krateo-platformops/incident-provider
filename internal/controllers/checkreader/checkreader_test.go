package checkreader

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/krateo-platformops/plumbing/kubeutil/event"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"
)

func list(gv string, resources ...metav1.APIResource) *metav1.APIResourceList {
	return &metav1.APIResourceList{GroupVersion: gv, APIResources: resources}
}

func res(name string, verbs ...string) metav1.APIResource {
	if len(verbs) == 0 {
		verbs = []string{"get", "list", "watch", "create", "update", "patch", "delete"}
	}
	return metav1.APIResource{Name: name, Verbs: verbs}
}

func rule(group string, resources ...string) rbacv1.PolicyRule {
	return rbacv1.PolicyRule{APIGroups: []string{group}, Resources: resources, Verbs: []string{"get", "list", "watch"}}
}

var cluster = []*metav1.APIResourceList{
	list("v1", res("pods"), res("pods/log", "get"), res("pods/exec", "create", "get"), res("secrets"),
		res("configmaps"), res("nodes"), res("nodes/proxy", "get", "create"), res("services"),
		res("services/proxy", "get"), res("serviceaccounts"), res("serviceaccounts/token", "create"),
		res("bindings", "create")),
	list("apps/v1", res("deployments"), res("deployments/scale", "get", "update")),
	list("github.krateo.io/v1alpha1", res("deployments"), res("pullrequests")),
	list("authorization.k8s.io/v1", res("subjectaccessreviews", "create")),
	list("external.example.io/v1", res("secrets"), res("vaults")),
	list("github.krateo.io/v1alpha2", res("pullrequests")),
}

func TestRulesGrantEveryReadableResourceButSecretsAndSubresources(t *testing.T) {
	want := []rbacv1.PolicyRule{
		rule("", "configmaps", "nodes", "pods", "serviceaccounts", "services"),
		rule("apps", "deployments"),
		rule("external.example.io", "vaults"),
		rule("github.krateo.io", "deployments", "pullrequests"),
	}
	if diff := cmp.Diff(want, Rules(cluster)); diff != "" {
		t.Errorf("rules (-want +got):\n%s", diff)
	}
}

type disco struct {
	lists []*metav1.APIResourceList
	err   error
}

func (d disco) ServerResourcesForGroupVersion(string) (*metav1.APIResourceList, error) {
	return nil, errors.New("unused")
}

func (d disco) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return nil, d.lists, d.err
}

func (d disco) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	return nil, errors.New("unused")
}

func (d disco) ServerPreferredNamespacedResources() ([]*metav1.APIResourceList, error) {
	return nil, errors.New("unused")
}

func newRefresher(t *testing.T, d disco, current []rbacv1.PolicyRule) (*refresher, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := rbacv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "check-reader"}, Rules: current}).Build()
	log := logging.NewSlogLogger(*slog.New(slog.DiscardHandler))
	return &refresher{o: Options{Role: "check-reader", Log: log}, disco: d, reader: c, writer: c, rec: event.NewNopRecorder()}, c
}

func rules(t *testing.T, c client.Client) []rbacv1.PolicyRule {
	t.Helper()
	role := &rbacv1.ClusterRole{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: "check-reader"}, role); err != nil {
		t.Fatal(err)
	}
	return role.Rules
}

func TestSyncWritesTheDiscoveredRules(t *testing.T) {
	r, c := newRefresher(t, disco{lists: cluster}, nil)
	if err := r.sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(Rules(cluster), rules(t, c)); diff != "" {
		t.Errorf("rules (-want +got):\n%s", diff)
	}
}

func TestSyncLeavesUnchangedRulesAlone(t *testing.T) {
	r, c := newRefresher(t, disco{lists: cluster}, Rules(cluster))
	before := &rbacv1.ClusterRole{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "check-reader"}, before)
	if err := r.sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := &rbacv1.ClusterRole{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "check-reader"}, after)
	if before.ResourceVersion != after.ResourceVersion {
		t.Errorf("an unchanged role was written: resourceVersion %s -> %s", before.ResourceVersion, after.ResourceVersion)
	}
}

func TestAGroupDiscoveryFailedForKeepsItsRules(t *testing.T) {
	failed := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
		{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("503"),
	}}
	current := []rbacv1.PolicyRule{rule("metrics.k8s.io", "nodes", "pods"), rule("gone.example.io", "things")}
	r, c := newRefresher(t, disco{lists: cluster, err: failed}, current)
	if err := r.sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := append(Rules(cluster), rule("metrics.k8s.io", "nodes", "pods"))
	if diff := cmp.Diff(want, rules(t, c)); diff != "" {
		t.Errorf("rules (-want +got):\n%s", diff)
	}
}

func TestKeptRulesCarryNoWildcardAndNoSubresource(t *testing.T) {
	failed := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
		{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("503"),
	}}
	current := []rbacv1.PolicyRule{rule("metrics.k8s.io", "*", "nodes", "nodes/other", "secrets")}
	r, c := newRefresher(t, disco{lists: cluster, err: failed}, current)
	if err := r.sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := append(Rules(cluster), rule("metrics.k8s.io", "nodes"))
	if diff := cmp.Diff(want, rules(t, c)); diff != "" {
		t.Errorf("rules (-want +got):\n%s", diff)
	}
}

// answering is a writer whose updates all end with err.
type answering struct {
	client.Writer
	err error
}

func (w answering) Update(context.Context, client.Object, ...client.UpdateOption) error { return w.err }

type recorded struct{ objects, messages []string }

func (r *recorded) Event(o runtime.Object, e event.Event) {
	r.objects = append(r.objects, o.(*rbacv1.ClusterRole).Name+" "+string(e.Reason))
	r.messages = append(r.messages, e.Message)
}

func TestARefusedWriteIsReported(t *testing.T) {
	gk := schema.GroupKind{Group: rbacv1.GroupName, Kind: "ClusterRole"}
	gr := schema.GroupResource{Group: rbacv1.GroupName, Resource: "clusterroles"}
	invalid := apierrors.NewInvalid(gk, "check-reader", nil)
	invalid.ErrStatus.Message += " denied by the policy read-roles"
	cases := []struct {
		name   string
		err    error
		events int
	}{
		{"refused by an admission policy", invalid, 1},
		{"refused for a missing right", apierrors.NewForbidden(gr, "check-reader", errors.New("read-roles")), 1},
		{"control: a conflict is not a refusal", apierrors.NewConflict(gr, "check-reader", errors.New("read-roles")), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			current := []rbacv1.PolicyRule{rule("apps", "deployments")}
			r, c := newRefresher(t, disco{lists: cluster}, current)
			rec := &recorded{}
			r.writer, r.rec = answering{err: tc.err}, rec
			err := r.sync(context.Background())
			if err == nil || !strings.Contains(err.Error(), "read-roles") {
				t.Fatalf("sync must return the API server's own words, got %v", err)
			}
			if len(rec.objects) != tc.events {
				t.Fatalf("want %d events, got %v", tc.events, rec.objects)
			}
			if tc.events == 1 && (rec.objects[0] != "check-reader ReadRoleRefused" || !strings.Contains(rec.messages[0], "read-roles")) {
				t.Errorf("the event must name the role and the reason: %v %v", rec.objects, rec.messages)
			}
			if diff := cmp.Diff(current, rules(t, c)); diff != "" {
				t.Errorf("rules changed (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAFailedDiscoveryWritesNothing(t *testing.T) {
	current := []rbacv1.PolicyRule{rule("apps", "deployments")}
	r, c := newRefresher(t, disco{err: errors.New("connection refused")}, current)
	if err := r.sync(context.Background()); err == nil {
		t.Error("sync succeeded on a failed discovery")
	}
	if diff := cmp.Diff(current, rules(t, c)); diff != "" {
		t.Errorf("rules changed (-want +got):\n%s", diff)
	}
}

func nres(name string, namespaced bool, verbs ...string) metav1.APIResource {
	r := res(name, verbs...)
	r.Namespaced = namespaced
	return r
}

var scoped = []*metav1.APIResourceList{
	list("v1", nres("pods", true), nres("pods/log", true, "get"), nres("pods/exec", true, "create", "get"),
		nres("secrets", true), nres("configmaps", true), nres("nodes", false), nres("namespaces", false),
		nres("serviceaccounts/token", true, "create")),
	list("apps/v1", nres("deployments", true)),
	list("rbac.authorization.k8s.io/v1", nres("clusterroles", false), nres("clusterrolebindings", false), nres("rolebindings", true)),
	list("external.example.io/v1", nres("secrets", true), nres("vaults", true), nres("clustervaults", false)),
}

func TestNamespacedRulesGrantNamespacedReadsOnly(t *testing.T) {
	want := []rbacv1.PolicyRule{
		rule("", "configmaps", "pods"),
		rule("apps", "deployments"),
		rule("external.example.io", "vaults"),
		rule("rbac.authorization.k8s.io", "rolebindings"),
	}
	got := NamespacedRules(scoped)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("rules (-want +got):\n%s", diff)
	}
	for _, r := range got {
		for _, res := range r.Resources {
			if res == "secrets" || res == "nodes" || res == "clusterroles" || res == "clusterrolebindings" || res == "namespaces" {
				t.Errorf("the tenant role grants %s", res)
			}
		}
	}
}

func TestSyncWritesTheTenantRole(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := rbacv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "check-reader"}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "check-reader-ns"}}).Build()
	log := logging.NewSlogLogger(*slog.New(slog.DiscardHandler))
	r := &refresher{o: Options{Role: "check-reader", TenantRole: "check-reader-ns", Log: log}, disco: disco{lists: scoped}, reader: c, writer: c, rec: event.NewNopRecorder()}
	if err := r.sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	role := &rbacv1.ClusterRole{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: "check-reader-ns"}, role); err != nil {
		t.Fatal(err)
	}
	want := append(NamespacedRules(scoped), rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get"}})
	if diff := cmp.Diff(want, role.Rules); diff != "" {
		t.Errorf("tenant rules (-want +got):\n%s", diff)
	}
	// Nothing in the tenant role reaches a subresource but pods/log get.
	for _, r := range role.Rules {
		for _, res := range r.Resources {
			if strings.Contains(res, "/") && !(res == "pods/log" && len(r.Verbs) == 1 && r.Verbs[0] == "get") {
				t.Errorf("subresource %s granted with %v", res, r.Verbs)
			}
		}
	}
	// A second pass changes nothing, the pods/log rule included.
	before := role.ResourceVersion
	if err := r.sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "check-reader-ns"}, role)
	if role.ResourceVersion != before {
		t.Error("an unchanged tenant role was written again")
	}
	// The platform role is still the cluster reader, without a pod's log.
	cr := &rbacv1.ClusterRole{}
	_ = c.Get(context.Background(), client.ObjectKey{Name: "check-reader"}, cr)
	if diff := cmp.Diff(Rules(scoped), cr.Rules); diff != "" {
		t.Errorf("platform rules (-want +got):\n%s", diff)
	}
}
