package incident

import (
	"context"
	"fmt"
	"slices"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ClosedReasonGuard decides whether the closed-reason annotation may be believed.
//
// The annotation observability.krateo.io/closed-reason makes resolution.by analysis-failed or
// alert-recovered. An annotation carries no identity: anyone who may edit an Incident may write it,
// and field managers are names a client chooses. The chart therefore renders a
// ValidatingAdmissionPolicy that lets only the users in closedReason.writers add, change or remove
// it (templates/closedreason.yaml). This guard is the controller's half: it believes the annotation
// only while that policy and its binding are live, deny, and are what the chart rendered (the
// fingerprints), and only when the chart was given writers at all. Otherwise a close is by user,
// whatever the annotation says. An unreadable policy fails closed.
type ClosedReasonGuard struct {
	reader client.Reader
	// Policy names the ValidatingAdmissionPolicy and the binding of the same name.
	Policy string
	// WantPolicyHash and WantBindingHash are the fingerprints the chart rendered. Empty (the chart
	// gives none without writers): nothing is believed.
	WantPolicyHash, WantBindingHash string
}

// NewClosedReasonGuard returns a guard reading the policy named policy past the cache.
func NewClosedReasonGuard(reader client.Reader, policy, policyHash, bindingHash string) *ClosedReasonGuard {
	return &ClosedReasonGuard{reader: reader, Policy: policy, WantPolicyHash: policyHash, WantBindingHash: bindingHash}
}

// Trusted reports whether the annotation may be believed, and when not, why. It reads the policy live
// every time and caches nothing: it runs once per incident, when spec.closed is first seen, and a
// stale yes would believe an annotation written after the policy was removed.
func (g *ClosedReasonGuard) Trusted(ctx context.Context) (bool, string) {
	if g == nil {
		return false, "no closed-reason policy is configured"
	}
	why := g.read(ctx)
	return why == "", why
}

func (g *ClosedReasonGuard) read(ctx context.Context) string {
	if g.Policy == "" {
		return "no closed-reason policy is configured"
	}
	if g.WantPolicyHash == "" || g.WantBindingHash == "" {
		return "closedReason.writers is empty: no policy is installed, so the annotation is not believed"
	}
	var p admissionregistrationv1.ValidatingAdmissionPolicy
	if err := g.reader.Get(ctx, types.NamespacedName{Name: g.Policy}, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Sprintf("the ValidatingAdmissionPolicy %s does not exist", g.Policy)
		}
		return fmt.Sprintf("cannot read the ValidatingAdmissionPolicy %s: %v", g.Policy, err)
	}
	var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
	if err := g.reader.Get(ctx, types.NamespacedName{Name: g.Policy}, &b); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s does not exist", g.Policy)
		}
		return fmt.Sprintf("cannot read the ValidatingAdmissionPolicyBinding %s: %v", g.Policy, err)
	}
	if b.Spec.PolicyName != g.Policy {
		return fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s binds policy %q, not %s", g.Policy, b.Spec.PolicyName, g.Policy)
	}
	if !slices.Contains(b.Spec.ValidationActions, admissionregistrationv1.Deny) {
		return fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s does not deny (actions %v)", g.Policy, b.Spec.ValidationActions)
	}
	if got := PolicyFingerprint(&p); got != g.WantPolicyHash {
		return fmt.Sprintf("the ValidatingAdmissionPolicy %s is not what the chart rendered (fingerprint %s, want %s): it was edited", g.Policy, got[:12], g.WantPolicyHash[:12])
	}
	if got := BindingFingerprint(&b); got != g.WantBindingHash {
		return fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s is not what the chart rendered (fingerprint %s, want %s): it was edited", g.Policy, got[:12], g.WantBindingHash[:12])
	}
	return ""
}
