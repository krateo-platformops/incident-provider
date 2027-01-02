// Package checkreader keeps the check pods' read access current. The rules of one ClusterRole,
// bound to the check service account, grant get, list and watch on every resource the API server
// serves except Secrets and subresources, rewritten from discovery so a resource installed later is
// readable too. The tenant role also gets a pod's log. The chart's admission policy
// <name>-read-roles limits what the controller may write into these roles to exactly that.
package checkreader

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/krateo-platformops/plumbing/kubeutil/event"
	"github.com/krateo-platformops/plumbing/kubeutil/eventrecorder"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"
)

// ReasonRoleRefused is the reason of the Warning Event on a ClusterRole whose new rules the API
// server refused. The role keeps the rules it has.
const ReasonRoleRefused event.Reason = "ReadRoleRefused"

const actionRefresh event.Action = "RefreshReadRole"

// verbs are the verbs every rule grants.
var verbs = []string{"get", "list", "watch"}

// Options configure the refresher.
type Options struct {
	// Role is the ClusterRole whose rules it writes. The chart creates it, without rules.
	Role string
	// TenantRole is the second ClusterRole it writes, for the tenant check service accounts: the
	// same reads, but only on namespaced resources, and one subresource: a pod's log. It is bound
	// only by RoleBinding, so it reads the one namespace of each binding. Empty: not managed.
	TenantRole string
	Interval   time.Duration
	Log        logging.Logger
}

// Setup adds the refresher to the manager. It runs on the leader, at start and then every
// Interval.
func Setup(mgr ctrl.Manager, o Options) error {
	disco, err := discovery.NewDiscoveryClientForConfig(mgr.GetConfig())
	if err != nil {
		return fmt.Errorf("discovery client: %w", err)
	}
	rec, err := eventrecorder.Create(context.Background(), mgr.GetConfig(), "check-reader", nil)
	if err != nil {
		return fmt.Errorf("event recorder: %w", err)
	}
	r := &refresher{o: o, disco: disco, reader: mgr.GetAPIReader(), writer: mgr.GetClient(), rec: event.NewAPIRecorder(rec)}
	return mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		t := time.NewTicker(o.Interval)
		defer t.Stop()
		for {
			if err := r.sync(ctx); err != nil {
				o.Log.Error(err, "check reader role not refreshed", "role", o.Role, "tenantRole", o.TenantRole)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
			}
		}
	}))
}

type refresher struct {
	o     Options
	disco discovery.ServerResourcesInterface
	// reader reads the role past the cache: the controller may read only that one ClusterRole,
	// so it cannot list them for an informer.
	reader client.Reader
	writer client.Writer
	rec    event.Recorder
}

// sync writes the rules of each role from discovery when they differ. A group discovery could not
// read keeps the rules it has, so an unhealthy aggregated API does not take reads away.
func (r *refresher) sync(ctx context.Context) error {
	_, lists, derr := r.disco.ServerGroupsAndResources()
	var failed []string
	if derr != nil {
		var gerr *discovery.ErrGroupDiscoveryFailed
		if !errors.As(derr, &gerr) {
			return fmt.Errorf("discovery: %w", derr)
		}
		for gv := range gerr.Groups {
			failed = append(failed, gv.Group)
		}
	}
	var errs []error
	if r.o.Role != "" {
		errs = append(errs, r.write(ctx, r.o.Role, func(cur []rbacv1.PolicyRule) []rbacv1.PolicyRule {
			return withKept(Rules(lists), cur, failed)
		}))
	}
	if r.o.TenantRole != "" {
		errs = append(errs, r.write(ctx, r.o.TenantRole, func(cur []rbacv1.PolicyRule) []rbacv1.PolicyRule {
			return append(withKept(NamespacedRules(lists), cur, failed), PodLogRule())
		}))
	}
	return errors.Join(errs...)
}

// write sets the rules of the named role to what rules computes from the current ones.
func (r *refresher) write(ctx context.Context, name string, rules func([]rbacv1.PolicyRule) []rbacv1.PolicyRule) error {
	role := &rbacv1.ClusterRole{}
	if err := r.reader.Get(ctx, client.ObjectKey{Name: name}, role); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("ClusterRole %s does not exist", name)
		}
		return err
	}
	want := rules(role.Rules)
	if equality.Semantic.DeepEqual(role.Rules, want) {
		return nil
	}
	role.Rules = want
	if err := r.writer.Update(ctx, role); err != nil {
		if apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
			err = fmt.Errorf("the API server refused the new rules of ClusterRole %s, it keeps the ones it has: %w", name, err)
			r.rec.Event(role, event.Warning(ReasonRoleRefused, actionRefresh, err))
		}
		return err
	}
	r.o.Log.Info("check reader role refreshed", "role", name, "groups", len(want))
	return nil
}

// excluded says a resource is never granted by a rule from discovery: Secrets hold credentials, in
// whatever group serves them, a subresource reads past the object, and a wildcard covers both.
func excluded(name string) bool {
	return name == "secrets" || strings.ContainsAny(name, "/*")
}

// Rules grants get, list and watch on every resource in lists that can be read, one rule per API
// group, except the excluded ones and every subresource: a subresource reads past the object
// (a pod's log, a node's or service's proxy), and kubectl get reads none.
func Rules(lists []*metav1.APIResourceList) []rbacv1.PolicyRule {
	return rulesOf(lists, false)
}

// NamespacedRules is Rules for the resources that live in a namespace only. Bound by RoleBinding it
// grants reads inside that namespace; no cluster-scoped object is covered, whatever the binding.
// It carries no subresource: PodLogRule adds the one that is wanted.
func NamespacedRules(lists []*metav1.APIResourceList) []rbacv1.PolicyRule {
	return rulesOf(lists, true)
}

// PodLogRule is the one subresource the tenant role grants: reading a pod's log. The platform role grants none: the chart gives
// its service account the logs namespace by namespace (checks.podLogNamespaces).
func PodLogRule() rbacv1.PolicyRule {
	return rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get"}}
}

func rulesOf(lists []*metav1.APIResourceList, namespacedOnly bool) []rbacv1.PolicyRule {
	byGroup := map[string][]string{}
	for _, l := range lists {
		if l == nil {
			continue
		}
		gv, err := schema.ParseGroupVersion(l.GroupVersion)
		if err != nil {
			continue
		}
		for _, res := range l.APIResources {
			if excluded(res.Name) || namespacedOnly && !res.Namespaced ||
				!slices.Contains(res.Verbs, "get") && !slices.Contains(res.Verbs, "list") {
				continue
			}
			if !slices.Contains(byGroup[gv.Group], res.Name) {
				byGroup[gv.Group] = append(byGroup[gv.Group], res.Name)
			}
		}
	}
	return sorted(byGroup)
}

// withKept adds to want the rules current holds for the groups discovery failed to read and
// want lacks.
func withKept(want, current []rbacv1.PolicyRule, failed []string) []rbacv1.PolicyRule {
	if len(failed) == 0 {
		return want
	}
	byGroup := map[string][]string{}
	for _, rule := range want {
		byGroup[rule.APIGroups[0]] = rule.Resources
	}
	discovered := func(g string) bool {
		return slices.ContainsFunc(want, func(r rbacv1.PolicyRule) bool { return r.APIGroups[0] == g })
	}
	for _, rule := range current {
		if !slices.Equal(rule.Verbs, verbs) {
			// Not a read rule of discovery's: the pods/log rule.
			continue
		}
		for _, g := range rule.APIGroups {
			if discovered(g) || !slices.Contains(failed, g) {
				continue
			}
			for _, res := range rule.Resources {
				if !excluded(res) && !slices.Contains(byGroup[g], res) {
					byGroup[g] = append(byGroup[g], res)
				}
			}
		}
	}
	return sorted(byGroup)
}

func sorted(byGroup map[string][]string) []rbacv1.PolicyRule {
	groups := make([]string, 0, len(byGroup))
	for g := range byGroup {
		groups = append(groups, g)
	}
	slices.Sort(groups)
	rules := make([]rbacv1.PolicyRule, 0, len(groups))
	for _, g := range groups {
		resources := slices.Clone(byGroup[g])
		slices.Sort(resources)
		rules = append(rules, rbacv1.PolicyRule{APIGroups: []string{g}, Resources: resources, Verbs: slices.Clone(verbs)})
	}
	return rules
}
