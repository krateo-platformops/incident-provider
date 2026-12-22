package incident

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
	"github.com/krateo-platformops/provider-runtime/pkg/resource"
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

	// The first switch-on: closedReason.writers goes from empty to set. The old pod has no fingerprints, the new
	// chart's policy is already live, and the writer's close was admitted by it.
	t.Run("an old pod without fingerprints and a live policy: held, then user", func(t *testing.T) {
		var none error
		c, _, _ := switchableReader(t, &none)
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, "", "")
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)
		for _, after := range []time.Duration{0, closedReasonSettle - time.Second} {
			if err := observeAt(t, e, inc, now.Add(after)); err != nil {
				t.Fatal(err)
			}
			if inc.Status.State == v1alpha1.StateClosed || inc.Status.Resolution != nil {
				t.Fatalf("after %s the close was recorded (by %q), want it held", after, resolvedBy(inc))
			}
		}
		if err := observeAt(t, e, inc, now.Add(closedReasonSettle+time.Second)); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByUser) {
			t.Errorf("after the window resolution.by = %q, want user", got)
		}
	})

	t.Run("an old pod without fingerprints, the new pod takes over inside the window: the writer", func(t *testing.T) {
		var none error
		c, ph, bh := switchableReader(t, &none)
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, "", "")
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)
		if err := observeAt(t, e, inc, now); err != nil || inc.Status.Resolution != nil {
			t.Fatalf("held: err %v, by %q", err, resolvedBy(inc))
		}
		n := newExternal(newKube(), now.Add(time.Minute))
		n.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, ph, bh)
		n.closedSettle = newSettleWindow()
		if err := observeAt(t, n, inc, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByAlertRecovered) {
			t.Errorf("resolution.by = %q, want alert-recovered", got)
		}
	})

	t.Run("control: no fingerprints and no policy at all: user at once", func(t *testing.T) {
		s := runtime.NewScheme()
		if err := admissionregistrationv1.AddToScheme(s); err != nil {
			t.Fatal(err)
		}
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(fake.NewClientBuilder().WithScheme(s).Build(), closedReasonPolicy, "", "")
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)
		if err := observeAt(t, e, inc, now); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByUser) {
			t.Errorf("resolution.by = %q, want user", got)
		}
	})

	// The mirror: the new pod, with fingerprints, is up before the policy is.
	t.Run("fingerprints configured, the policy missing: held, then user after the window", func(t *testing.T) {
		s := runtime.NewScheme()
		if err := admissionregistrationv1.AddToScheme(s); err != nil {
			t.Fatal(err)
		}
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(fake.NewClientBuilder().WithScheme(s).Build(), closedReasonPolicy, stale, stale)
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)
		if err := observeAt(t, e, inc, now); err != nil || inc.Status.Resolution != nil {
			t.Fatalf("held: err %v, by %q", err, resolvedBy(inc))
		}
		if err := observeAt(t, e, inc, now.Add(closedReasonSettle-time.Second)); err != nil || inc.Status.Resolution != nil {
			t.Fatalf("still held: err %v, by %q", err, resolvedBy(inc))
		}
		if err := observeAt(t, e, inc, now.Add(closedReasonSettle+time.Second)); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByUser) {
			t.Errorf("after the window resolution.by = %q, want user", got)
		}
	})

	t.Run("fingerprints configured, the policy appears inside the window: believed", func(t *testing.T) {
		var none error
		c, ph, bh := switchableReader(t, &none)
		empty := runtime.NewScheme()
		if err := admissionregistrationv1.AddToScheme(empty); err != nil {
			t.Fatal(err)
		}
		missing := fake.NewClientBuilder().WithScheme(empty).Build()
		e := newExternal(newKube(), now)
		e.closedReason = NewClosedReasonGuard(missing, closedReasonPolicy, ph, bh)
		e.closedSettle = newSettleWindow()
		inc := writerClosed(v1alpha1.ClosedReasonAlertRecovered)
		if err := observeAt(t, e, inc, now); err != nil || inc.Status.Resolution != nil {
			t.Fatalf("held: err %v, by %q", err, resolvedBy(inc))
		}
		e.closedReason = NewClosedReasonGuard(c, closedReasonPolicy, ph, bh) // the policy has appeared
		if err := observeAt(t, e, inc, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := resolvedBy(inc); got != string(v1alpha1.ResolvedByAlertRecovered) {
			t.Errorf("resolution.by = %q, want alert-recovered", got)
		}
	})
}

// An incident held by the settle window is looked at again when the hold ends, not only at the next
// poll, with and without a script (alert-recovered closes incidents that have none).
func TestSettleHookWakesAHeldIncidentAtTheEndOfItsWindow(t *testing.T) {
	now := t0.Add(10 * time.Minute)
	poll := time.Minute
	withScript := newIncident(v1alpha1.StateOpen)
	noScript := newIncident(v1alpha1.StateOpen)
	withScript.UID, noScript.UID = "with-script", "no-script"
	base := func(mg resource.Managed, p time.Duration) time.Duration { return p }

	hold := func(w *settleWindow, uid types.UID, seen time.Time) {
		if !w.waiting(uid, seen) {
			t.Fatal("the wait did not start")
		}
	}
	for _, inc := range []*v1alpha1.Incident{withScript, noScript} {
		t.Run(string(inc.UID), func(t *testing.T) {
			w := newSettleWindow()
			hook := settleHook(base, w, func() time.Time { return now })
			if got := hook(inc, poll); got != poll {
				t.Errorf("not held: %s, want the poll interval %s as today", got, poll)
			}
			hold(w, inc.UID, now.Add(-closedReasonSettle+20*time.Second))
			if got := hook(inc, 10*time.Minute); got != 20*time.Second {
				t.Errorf("20 s left: %s, want 20s", got)
			}
			if got := hook(inc, 5*time.Second); got != 5*time.Second {
				t.Errorf("a nearer poll wins: %s, want 5s", got)
			}
			w2 := newSettleWindow()
			hold(w2, inc.UID, now.Add(-closedReasonSettle+200*time.Millisecond))
			if got := settleHook(base, w2, func() time.Time { return now })(inc, 10*time.Minute); got != time.Second {
				t.Errorf("0.2 s left: %s, want 1s, never 0", got)
			}
		})
	}
	// A hold that has ended asks for nothing: the poll interval as today (the close is recorded on this pass).
	w := newSettleWindow()
	hold(w, withScript.UID, now.Add(-closedReasonSettle-time.Second))
	if got := settleHook(base, w, func() time.Time { return now })(withScript, poll); got != poll {
		t.Errorf("an ended hold: %s, want %s", got, poll)
	}
}
