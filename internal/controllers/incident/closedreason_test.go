package incident

import (
	"context"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const closedReasonPolicy = "incident-provider-closed-reason"

func closedReasonObjects() (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
	scope := admissionregistrationv1.AllScopes
	p := &admissionregistrationv1.ValidatingAdmissionPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: closedReasonPolicy},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicySpec{
			FailurePolicy: ptr.To(admissionregistrationv1.Fail),
			MatchConstraints: &admissionregistrationv1.MatchResources{
				MatchPolicy: ptr.To(admissionregistrationv1.Equivalent),
				ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{RuleWithOperations: admissionregistrationv1.RuleWithOperations{
					Operations: []admissionregistrationv1.OperationType{"CREATE", "UPDATE"},
					Rule:       admissionregistrationv1.Rule{APIGroups: []string{"observability.krateo.io"}, APIVersions: []string{"*"}, Resources: []string{"incidents", "incidents/*"}, Scope: &scope},
				}}},
			},
			Validations: []admissionregistrationv1.Validation{{Expression: `!variables.changed || request.userInfo.username in ["w"]`, Message: "m"}},
		},
	}
	b := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Name: closedReasonPolicy},
		Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
			PolicyName: closedReasonPolicy, ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
		},
	}
	return p, b
}

// TestClosedReasonGuard: the annotation is believed only with writers, a live policy and binding that
// deny, and fingerprints equal to the rendered ones. The first case is the planted control: it
// must be believed, or every refusal below proves nothing.
func TestClosedReasonGuard(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) (drop string)
		noHash  bool
		noName  bool
		trusted bool
		why     string
	}{
		{name: "live, unedited, with writers", trusted: true},
		{name: "no writers (the chart gives no fingerprints)", noHash: true, why: "writers is empty"},
		{name: "no policy named", noName: true, why: "no closed-reason policy"},
		{name: "policy removed", mutate: func(*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			return "policy"
		}, why: "does not exist"},
		{name: "binding removed", mutate: func(*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			return "binding"
		}, why: "does not exist"},
		{name: "binding only warns", mutate: func(_ *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			b.Spec.ValidationActions = []admissionregistrationv1.ValidationAction{admissionregistrationv1.Warn}
			return ""
		}, why: "does not deny"},
		{name: "binding names another policy", mutate: func(_ *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			b.Spec.PolicyName = "other"
			return ""
		}, why: "binds policy"},
		{name: "the writer list was widened by hand", mutate: func(p *admissionregistrationv1.ValidatingAdmissionPolicy, _ *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			p.Spec.Validations[0].Expression = `!variables.changed || request.userInfo.username in ["w", "everyone"]`
			return ""
		}, why: "it was edited"},
		{name: "failure policy relaxed to Ignore", mutate: func(p *admissionregistrationv1.ValidatingAdmissionPolicy, _ *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			p.Spec.FailurePolicy = ptr.To(admissionregistrationv1.Ignore)
			return ""
		}, why: "it was edited"},
		{name: "create removed from the operations", mutate: func(p *admissionregistrationv1.ValidatingAdmissionPolicy, _ *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			p.Spec.MatchConstraints.ResourceRules[0].Operations = []admissionregistrationv1.OperationType{"UPDATE"}
			return ""
		}, why: "it was edited"},
		{name: "subresources removed from the resources", mutate: func(p *admissionregistrationv1.ValidatingAdmissionPolicy, _ *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			p.Spec.MatchConstraints.ResourceRules[0].Resources = []string{"incidents"}
			return ""
		}, why: "it was edited"},
		{name: "binding narrowed to a namespace", mutate: func(_ *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			b.Spec.MatchResources = &admissionregistrationv1.MatchResources{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}}
			return ""
		}, why: "it was edited"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, b := closedReasonObjects()
			wantP, wantB := PolicyFingerprint(p), BindingFingerprint(b)
			drop := ""
			if tc.mutate != nil {
				drop = tc.mutate(p, b)
			}
			objs := []client.Object{}
			if drop != "policy" {
				objs = append(objs, p)
			}
			if drop != "binding" {
				objs = append(objs, b)
			}
			s := runtime.NewScheme()
			if err := admissionregistrationv1.AddToScheme(s); err != nil {
				t.Fatal(err)
			}
			cb := fake.NewClientBuilder().WithScheme(s)
			for _, o := range objs {
				cb = cb.WithObjects(o)
			}
			name, ph, bh := closedReasonPolicy, wantP, wantB
			if tc.noHash {
				ph, bh = "", ""
			}
			if tc.noName {
				name = ""
			}
			g := NewClosedReasonGuard(cb.Build(), name, ph, bh)
			got, why := g.Trusted(context.Background())
			if got != tc.trusted {
				t.Fatalf("Trusted = %v (%s), want %v", got, why, tc.trusted)
			}
			if !tc.trusted && !strings.Contains(why, tc.why) {
				t.Errorf("why = %q, want it to contain %q", why, tc.why)
			}
		})
	}
	var nilGuard *ClosedReasonGuard
	if got, _ := nilGuard.Trusted(context.Background()); got {
		t.Error("a nil guard believes the annotation")
	}
}
