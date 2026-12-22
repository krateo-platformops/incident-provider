package incident

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// switchableReader finds the closed-reason policy and binding, and fails every read of them with
// *fault while it is not nil. It returns the guard's fingerprints.
func switchableReader(t *testing.T, fault *error) (client.Client, string, string) {
	t.Helper()
	p, b := closedReasonObjects()
	s := runtime.NewScheme()
	if err := admissionregistrationv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(p, b).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if *fault != nil {
				return *fault
			}
			return cl.Get(ctx, key, obj, opts...)
		},
	}).Build()
	return c, PolicyFingerprint(p), BindingFingerprint(b)
}

// writerClosed is an incident the writer closed in one patch with the annotation reason: when the
// controller believes the annotation, resolution.by is that reason; when not, user.
func writerClosed(reason string) *v1alpha1.Incident {
	return newIncident(v1alpha1.StateOpen, withReproduced("True"), closedWith(reason, entry(writerManager, "", fieldsClosedReason)))
}

func observeAt(t *testing.T, e *external, inc *v1alpha1.Incident, at time.Time) error {
	t.Helper()
	e.now = func() time.Time { return at }
	_, err := e.Observe(context.Background(), inc)
	return err
}

func resolvedBy(inc *v1alpha1.Incident) string {
	if inc.Status.Resolution == nil {
		return ""
	}
	return string(inc.Status.Resolution.By)
}

// A policy that cannot be read must not close an incident as by user for good: Observe fails and is
// retried, and once the policy reads again the writer's close is recorded as the writer's.
func TestObserveRetriesWhenTheClosedReasonPolicyCannotBeRead(t *testing.T) {
	now := t0.Add(10 * time.Minute)
	for _, fault := range []error{context.DeadlineExceeded, errors.New("the server is currently unable to handle the request")} {
		t.Run(fault.Error(), func(t *testing.T) {
			var broken error
			c, ph, bh := switchableReader(t, &broken)
			e := newExternal(newKube(), now)
			e.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, ph, bh)
			e.closedSettle = newSettleWindow()
			inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)

			broken = fault
			err := observeAt(t, e, inc, now)
			if err == nil || !errors.Is(err, fault) {
				t.Fatalf("Observe = %v, want an error that carries %v", err, fault)
			}
			if inc.Status.State == v1alpha1.StateClosed || inc.Status.Resolution != nil {
				t.Fatalf("an unreadable policy closed the incident: state %s, resolution.by %q", inc.Status.State, resolvedBy(inc))
			}

			broken = nil
			if err := observeAt(t, e, inc, now.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByAlertRecovered) {
				t.Errorf("after the policy read again: resolution.by = %q, want alert-recovered", got)
			}
		})
	}

	t.Run("an incident with no annotation needs no read: a person's close is not held up by the API server", func(t *testing.T) {
		var fault error = context.DeadlineExceeded
		c, ph, bh := switchableReader(t, &fault)
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, ph, bh)
		e.closedSettle = newSettleWindow()
		inc := writerClosed("")
		if err := observeAt(t, e, inc, now); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByUser) {
			t.Errorf("resolution.by = %q, want user", got)
		}
	})
}

// During an upgrade that changes the writers, the live policy is the new chart's while the old pod
// still holds the old fingerprints. The close is held for closedReasonSettle, so the new pod can
// record it as the writer's; only after that is it recorded as by user. The control is an
// unchanged policy: recorded at once as the writer's.
func TestObserveHoldsAClosedReasonCloseWhileThePolicyDiffersFromTheCharts(t *testing.T) {
	now := t0.Add(10 * time.Minute)
	stale := strings.Repeat("0", 64)

	t.Run("control: the policy is the chart's, believed at once", func(t *testing.T) {
		var none error
		c, ph, bh := switchableReader(t, &none)
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, ph, bh)
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)
		if err := observeAt(t, e, inc, now); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByAlertRecovered) {
			t.Fatalf("resolution.by = %q, want alert-recovered", got)
		}
	})

	t.Run("an old pod: held for the settle window, then user", func(t *testing.T) {
		var none error
		c, _, bh := switchableReader(t, &none)
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, stale, bh) // the old chart's fingerprint
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)

		for _, after := range []time.Duration{0, time.Minute, closedReasonSettle - time.Second} {
			if err := observeAt(t, e, inc, now.Add(after)); err != nil {
				t.Fatal(err)
			}
			if inc.Status.State == v1alpha1.StateClosed || inc.Status.Resolution != nil {
				t.Fatalf("after %s the close was recorded (state %s, by %q), want it held", after, inc.Status.State, resolvedBy(inc))
			}
		}
		if err := observeAt(t, e, inc, now.Add(closedReasonSettle+time.Second)); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByUser) {
			t.Errorf("after the settle window resolution.by = %q, want user", got)
		}
	})

	t.Run("the new pod takes over inside the window and records the writer", func(t *testing.T) {
		var none error
		c, ph, bh := switchableReader(t, &none)
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, stale, bh)
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)
		if err := observeAt(t, e, inc, now); err != nil || inc.Status.Resolution != nil {
			t.Fatalf("held: err %v, by %q", err, resolvedBy(inc))
		}
		// The new pod: its own fingerprints, a fresh settle window.
		n := newExternal(newKube(), now.Add(2*time.Minute))
		n.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, ph, bh)
		n.closedSettle = newSettleWindow()
		if err := observeAt(t, n, inc, now.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByAlertRecovered) {
			t.Errorf("resolution.by = %q, want alert-recovered", got)
		}
	})

	t.Run("a policy that is missing is not an upgrade: user at once", func(t *testing.T) {
		s := runtime.NewScheme()
		if err := admissionregistrationv1.AddToScheme(s); err != nil {
			t.Fatal(err)
		}
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(fake.NewClientBuilder().WithScheme(s).Build(), closedReasonPolicy, stale, stale)
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)
		if err := observeAt(t, e, inc, now); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByUser) {
			t.Errorf("resolution.by = %q, want user", got)
		}
	})
}
