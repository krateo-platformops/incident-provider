package incident

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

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
// whatever the annotation says. A policy that cannot be read is not an answer: Check returns an error and the
// caller retries.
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

// Trust is the guard's answer.
type Trust struct {
	// Believed: the annotation may be believed.
	Believed bool
	// Why says, when not Believed, why not.
	Why string
	// Differs: the policy and its binding exist, but one of them is not what this controller's chart
	// rendered. That is an edit, or an upgrade that changed closedReason.writers while this pod,
	// still running the old chart's fingerprints, was not yet replaced. The caller waits a few
	// minutes on it (closedReasonSettle) before it records a close as by user for good.
	Differs bool
}

// Check reports whether the annotation may be believed, and when not, why. It reads the policy live
// every time and caches nothing: it runs once per incident, when spec.closed is first seen, and a
// stale yes would believe an annotation written after the policy was removed.
//
// The error is for a policy that could not be READ (a time-out, an API server restarting, a
// refused call). That says nothing about the policy, so it is not an answer: the caller retries,
// and never records a close as by user because of it. "Does not exist", "does not deny" and "was
// edited" are answers, not errors.
func (g *ClosedReasonGuard) Check(ctx context.Context) (Trust, error) {
	if g == nil {
		return Trust{Why: "no closed-reason policy is configured"}, nil
	}
	return g.read(ctx)
}

func (g *ClosedReasonGuard) read(ctx context.Context) (Trust, error) {
	if g.Policy == "" {
		return Trust{Why: "no closed-reason policy is configured"}, nil
	}
	if g.WantPolicyHash == "" || g.WantBindingHash == "" {
		return Trust{Why: "closedReason.writers is empty: no policy is installed, so the annotation is not believed"}, nil
	}
	var p admissionregistrationv1.ValidatingAdmissionPolicy
	if err := g.reader.Get(ctx, types.NamespacedName{Name: g.Policy}, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return Trust{Why: fmt.Sprintf("the ValidatingAdmissionPolicy %s does not exist", g.Policy)}, nil
		}
		return Trust{}, fmt.Errorf("cannot read the ValidatingAdmissionPolicy %s: %w", g.Policy, err)
	}
	var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
	if err := g.reader.Get(ctx, types.NamespacedName{Name: g.Policy}, &b); err != nil {
		if apierrors.IsNotFound(err) {
			return Trust{Why: fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s does not exist", g.Policy)}, nil
		}
		return Trust{}, fmt.Errorf("cannot read the ValidatingAdmissionPolicyBinding %s: %w", g.Policy, err)
	}
	if b.Spec.PolicyName != g.Policy {
		return Trust{Why: fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s binds policy %q, not %s", g.Policy, b.Spec.PolicyName, g.Policy)}, nil
	}
	if !slices.Contains(b.Spec.ValidationActions, admissionregistrationv1.Deny) {
		return Trust{Why: fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s does not deny (actions %v)", g.Policy, b.Spec.ValidationActions)}, nil
	}
	if got := PolicyFingerprint(&p); got != g.WantPolicyHash {
		return Trust{Differs: true, Why: fmt.Sprintf("the ValidatingAdmissionPolicy %s is not what the chart rendered (fingerprint %s, want %s): it was edited", g.Policy, got[:12], g.WantPolicyHash[:12])}, nil
	}
	if got := BindingFingerprint(&b); got != g.WantBindingHash {
		return Trust{Differs: true, Why: fmt.Sprintf("the ValidatingAdmissionPolicyBinding %s is not what the chart rendered (fingerprint %s, want %s): it was edited", g.Policy, got[:12], g.WantBindingHash[:12])}, nil
	}
	return Trust{Believed: true}, nil
}

// closedReasonSettle is how long a close whose annotation the controller does not believe because
// the policy differs from its own chart's is held, before it is recorded as by user. During an
// upgrade that changes closedReason.writers the new policy is live while the old pod, with the old
// fingerprints, is still running; the old pod is gone within minutes, and the new one believes the
// policy. Recording "user" at once would make that close wrong for good: Closed is final.
const closedReasonSettle = 5 * time.Minute

// settleWindow remembers, in memory, since when each incident has been seen with a differing
// policy. A restart forgets it, which only starts the wait again.
type settleWindow struct {
	mu    sync.Mutex
	first map[types.UID]time.Time
}

func newSettleWindow() *settleWindow { return &settleWindow{first: map[types.UID]time.Time{}} }

// waiting reports whether uid has been seen with a differing policy for less than
// closedReasonSettle, and starts the wait the first time. A nil window never waits.
func (w *settleWindow) waiting(uid types.UID, now time.Time) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	t, ok := w.first[uid]
	if !ok {
		w.first[uid] = now
		return true
	}
	return now.Sub(t) < closedReasonSettle
}

func (w *settleWindow) forget(uid types.UID) {
	if w == nil {
		return
	}
	w.mu.Lock()
	delete(w.first, uid)
	w.mu.Unlock()
}
