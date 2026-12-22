package incident

import (
	"context"
	"errors"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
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
		// An old pod started with no writers has no fingerprints; a policy that exists is the new chart's, being rolled out.
		{name: "no fingerprints, a policy exists (writers was just set): held", noHash: true, why: "without fingerprints"},
		{name: "no fingerprints and no policy (no writers)", noHash: true, why: "writers is empty", mutate: func(*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
			return "both"
		}},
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
			if drop != "policy" && drop != "both" {
				objs = append(objs, p)
			}
			if drop != "binding" && drop != "both" {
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
			tr, err := g.Check(context.Background())
			if err != nil {
				t.Fatalf("Check failed on a policy that was read: %v", err)
			}
			if tr.Believed != tc.trusted {
				t.Fatalf("Believed = %v (%s), want %v", tr.Believed, tr.Why, tc.trusted)
			}
			if !tc.trusted && !strings.Contains(tr.Why, tc.why) {
				t.Errorf("why = %q, want it to contain %q", tr.Why, tc.why)
			}
			// A differing, a missing (with fingerprints configured) or an unprinted-but-existing policy can be a roll-out under way.
			if wantDiffers := strings.Contains(tc.why, "it was edited") || strings.Contains(tc.why, "does not exist") || strings.Contains(tc.why, "without fingerprints"); tr.Differs != wantDiffers {
				t.Errorf("Differs = %v, want %v", tr.Differs, wantDiffers)
			}
		})
	}
	var nilGuard *ClosedReasonGuard
	if tr, err := nilGuard.Check(context.Background()); err != nil || tr.Believed {
		t.Errorf("a nil guard: Believed = %v, err = %v, want not believed and no error", tr.Believed, err)
	}
}

// failingReader is a client that finds the closed-reason policy and its binding, and fails the read
// of the kind named by failKind with err (the planted fault); an empty failKind fails nothing.
func failingReader(t *testing.T, failKind string, err error) (client.Client, string, string) {
	t.Helper()
	p, b := closedReasonObjects()
	s := runtime.NewScheme()
	if e := admissionregistrationv1.AddToScheme(s); e != nil {
		t.Fatal(e)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(p, b).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			switch obj.(type) {
			case *admissionregistrationv1.ValidatingAdmissionPolicy:
				if failKind == "policy" {
					return err
				}
			case *admissionregistrationv1.ValidatingAdmissionPolicyBinding:
				if failKind == "binding" {
					return err
				}
			}
			return cl.Get(ctx, key, obj, opts...)
		},
	}).Build()
	return c, PolicyFingerprint(p), BindingFingerprint(b)
}

// TestClosedReasonGuardUnreadablePolicyIsAnErrorNotAnAnswer: a time-out or a refused call on the policy or
// its binding is not "the policy does not exist". It is an error the caller retries, never a "no"
// that records a close as by user for good. The control, a failure-free read of the same objects, is believed.
func TestClosedReasonGuardUnreadablePolicyIsAnErrorNotAnAnswer(t *testing.T) {
	c, ph, bh := failingReader(t, "", nil)
	tr, err := NewClosedReasonGuard(c, closedReasonPolicy, ph, bh).Check(context.Background())
	if err != nil || !tr.Believed {
		t.Fatalf("control: Believed = %v (%s), err = %v, want believed", tr.Believed, tr.Why, err)
	}
	faults := map[string]error{
		"time-out":                     context.DeadlineExceeded,
		"the API server is restarting": errors.New("the server is currently unable to handle the request"),
		"forbidden":                    errors.New("forbidden"),
	}
	for _, kind := range []string{"policy", "binding"} {
		for name, fault := range faults {
			t.Run(kind+": "+name, func(t *testing.T) {
				c, ph, bh := failingReader(t, kind, fault)
				tr, err := NewClosedReasonGuard(c, closedReasonPolicy, ph, bh).Check(context.Background())
				if err == nil {
					t.Fatalf("an unreadable %s was answered (Believed = %v, why %q), want an error", kind, tr.Believed, tr.Why)
				}
				if !errors.Is(err, fault) {
					t.Errorf("the error lost its cause: %v", err)
				}
				if tr.Believed || tr.Differs {
					t.Errorf("an error came with an answer: %+v", tr)
				}
			})
		}
	}
}
