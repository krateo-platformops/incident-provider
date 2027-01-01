package incident

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/krateo-platformops/provider-runtime/pkg/logging"
	"github.com/krateo-platformops/provider-runtime/pkg/reconciler"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

func closedFixture(t *testing.T, resolvedAgo time.Duration, deleting bool) (*closedReconciler, client.Client, *v1alpha1.Incident, time.Time) {
	t.Helper()
	return closedFixtureWith(t, resolvedAgo, deleting, reconciler.FinalizerNames()[0])
}

func closedFixtureWith(t *testing.T, resolvedAgo time.Duration, deleting bool, finalizers ...string) (*closedReconciler, client.Client, *v1alpha1.Incident, time.Time) {
	t.Helper()
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.SchemeBuilder.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC)
	inc := &v1alpha1.Incident{
		ObjectMeta: metav1.ObjectMeta{Name: "closed-1", Namespace: "krateo-system", UID: "u-1", Finalizers: finalizers},
		Spec:       v1alpha1.IncidentSpec{AlertRef: v1alpha1.AlertRef{Name: "a", Namespace: "krateo-system"}, Closed: true},
		Status: v1alpha1.IncidentStatus{State: v1alpha1.StateClosed,
			Resolution: &v1alpha1.Resolution{By: v1alpha1.ResolvedByUser, At: metav1.NewTime(now.Add(-resolvedAgo))}},
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "check-cm", Namespace: "krateo-checks", Labels: map[string]string{labelIncidentUID: "u-1"}}}
	other := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "other-cm", Namespace: "krateo-checks", Labels: map[string]string{labelIncidentUID: "u-2"}}}
	kube := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&v1alpha1.Incident{}).WithObjects(inc, cm, other).Build()
	if deleting {
		if err := kube.Delete(context.Background(), inc); err != nil {
			t.Fatal(err)
		}
	}
	r := &closedReconciler{cache: kube, kube: kube, reader: kube, pods: "krateo-checks",
		cfg: Config{Retention: 30 * 24 * time.Hour}, log: logging.NewNopLogger(), now: func() time.Time { return now }}
	return r, kube, inc, now
}

func reqOf(inc *v1alpha1.Incident) reconcile.Request {
	return reconcile.Request{NamespacedName: types.NamespacedName{Namespace: inc.Namespace, Name: inc.Name}}
}

func TestClosedRetention(t *testing.T) {
	t.Run("within retention: kept, requeued at most maxRetentionRequeue later", func(t *testing.T) {
		r, kube, inc, _ := closedFixture(t, 24*time.Hour, false)
		res, err := r.Reconcile(context.Background(), reqOf(inc))
		if err != nil {
			t.Fatal(err)
		}
		if res.RequeueAfter != maxRetentionRequeue {
			t.Errorf("RequeueAfter = %v, want %v (29 days remain)", res.RequeueAfter, maxRetentionRequeue)
		}
		if err := kube.Get(context.Background(), client.ObjectKeyFromObject(inc), &v1alpha1.Incident{}); err != nil {
			t.Errorf("incident gone: %v", err)
		}
	})
	t.Run("close to its end: requeued for exactly then", func(t *testing.T) {
		r, _, inc, _ := closedFixture(t, 30*24*time.Hour-time.Hour, false)
		res, err := r.Reconcile(context.Background(), reqOf(inc))
		if err != nil {
			t.Fatal(err)
		}
		if res.RequeueAfter != time.Hour+time.Second {
			t.Errorf("RequeueAfter = %v, want 1h1s", res.RequeueAfter)
		}
	})
	t.Run("past retention: deleted (the fake has no finalizer handling: it is marked deleted)", func(t *testing.T) {
		r, kube, inc, _ := closedFixture(t, 31*24*time.Hour, false)
		if _, err := r.Reconcile(context.Background(), reqOf(inc)); err != nil {
			t.Fatal(err)
		}
		got := &v1alpha1.Incident{}
		err := kube.Get(context.Background(), client.ObjectKeyFromObject(inc), got)
		if err == nil && got.DeletionTimestamp.IsZero() {
			t.Error("incident past its retention neither deleted nor deleting")
		}
	})
	t.Run("retention 0: kept for ever, no requeue", func(t *testing.T) {
		r, _, inc, _ := closedFixture(t, 365*24*time.Hour, false)
		r.cfg.Retention = 0
		res, err := r.Reconcile(context.Background(), reqOf(inc))
		if err != nil || res.RequeueAfter != 0 {
			t.Errorf("res = %+v, err = %v; want nothing", res, err)
		}
	})
	t.Run("not Closed after all: left to the Incident controller", func(t *testing.T) {
		r, kube, inc, _ := closedFixture(t, 31*24*time.Hour, false)
		cur := &v1alpha1.Incident{}
		_ = kube.Get(context.Background(), client.ObjectKeyFromObject(inc), cur)
		cur.Status.State = v1alpha1.StateResolved
		if err := kube.Status().Update(context.Background(), cur); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Reconcile(context.Background(), reqOf(inc)); err != nil {
			t.Fatal(err)
		}
		if err := kube.Get(context.Background(), client.ObjectKeyFromObject(inc), &v1alpha1.Incident{}); err != nil {
			t.Errorf("a Resolved incident was deleted by the Closed controller: %v", err)
		}
	})
}

func TestClosedFinalize(t *testing.T) {
	r, kube, inc, _ := closedFixture(t, time.Hour, true)
	if _, err := r.Reconcile(context.Background(), reqOf(inc)); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(context.Background(), client.ObjectKeyFromObject(inc), &v1alpha1.Incident{}); !apierrors.IsNotFound(err) {
		t.Errorf("deleting incident still present after finalize: %v", err)
	}
	if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "krateo-checks", Name: "check-cm"}, &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Errorf("its check ConfigMap was kept: %v", err)
	}
	if err := kube.Get(context.Background(), types.NamespacedName{Namespace: "krateo-checks", Name: "other-cm"}, &corev1.ConfigMap{}); err != nil {
		t.Errorf("another incident's ConfigMap was deleted: %v", err)
	}
}

// A Closed incident is finalized whichever name the runtime put on it, and a finalizer that is
// not the runtime's survives. The new name is the one provider-runtime v1.28.0 starts writing.
func TestClosedFinalizeNames(t *testing.T) {
	const old, qualified, other = "finalizer.managedresource.krateo.io", "managedresource.krateo.io/finalizer", "example.com/other"
	for _, tc := range []struct {
		name      string
		fins      []string
		wantGone  bool
		wantFinal []string
	}{
		{"old name only", []string{old}, true, nil},
		{"new name only", []string{qualified}, true, nil},
		{"both names", []string{old, qualified}, true, nil},
		{"new name and another controller's", []string{qualified, other}, false, []string{other}},
		{"old name and another controller's", []string{other, old}, false, []string{other}},
		{"only another controller's: untouched", []string{other}, false, []string{other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, kube, inc, _ := closedFixtureWith(t, time.Hour, true, tc.fins...)
			if _, err := r.Reconcile(context.Background(), reqOf(inc)); err != nil {
				t.Fatal(err)
			}
			var got v1alpha1.Incident
			err := kube.Get(context.Background(), client.ObjectKeyFromObject(inc), &got)
			if tc.wantGone {
				if !apierrors.IsNotFound(err) {
					t.Fatalf("incident still present (err=%v, finalizers=%v)", err, got.Finalizers)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Finalizers) != len(tc.wantFinal) || (len(tc.wantFinal) > 0 && got.Finalizers[0] != tc.wantFinal[0]) {
				t.Errorf("finalizers = %v, want %v", got.Finalizers, tc.wantFinal)
			}
		})
	}
}

// The runtime's accepted names are the two this provider's tests spell out; a change there is
// a reason to revisit them.
func TestRuntimeFinalizerNames(t *testing.T) {
	for _, n := range []string{"finalizer.managedresource.krateo.io", "managedresource.krateo.io/finalizer"} {
		if !isRuntimeFinalizer(n) {
			t.Errorf("%s is not recognised as the runtime's finalizer", n)
		}
	}
	if isRuntimeFinalizer("example.com/other") {
		t.Error("another controller's finalizer recognised as the runtime's")
	}
}

// An incident whose stored output cannot be removed still goes once its retention is over, and one that is gone leaves nothing behind.
func TestClosedScrubAndRetention(t *testing.T) {
	for _, tc := range []struct {
		name string
		ago  time.Duration
		gone bool
	}{
		{"past its retention", 31 * 24 * time.Hour, true},
		{"within it", time.Hour, false},
	} {
		r, kube, inc, _ := closedFixtureWith(t, tc.ago, false)
		if err := kube.Get(context.Background(), client.ObjectKeyFromObject(inc), inc); err != nil {
			t.Fatal(err)
		}
		inc.Status.LastChecks = &v1alpha1.LastChecks{Verify: &v1alpha1.LastCheck{Exit: exit(2), Since: inc.Status.Resolution.At, Output: "PLANTED"}}
		if err := kube.Status().Update(context.Background(), inc); err != nil {
			t.Fatal(err)
		}
		r.kube = interceptor.NewClient(kube.(client.WithWatch), interceptor.Funcs{SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
			return errors.New("refused")
		}})
		if _, err := r.Reconcile(context.Background(), reqOf(inc)); err == nil {
			t.Errorf("%s: the refused write is not reported", tc.name)
		}
		err := kube.Get(context.Background(), client.ObjectKeyFromObject(inc), &v1alpha1.Incident{})
		if apierrors.IsNotFound(err) != tc.gone {
			t.Errorf("%s: gone %t (%v), want %t", tc.name, apierrors.IsNotFound(err), err, tc.gone)
		}
	}

	r, kube, inc, _ := closedFixtureWith(t, time.Hour, false)
	held := func() (n int) {
		r.scrubbed.Range(func(any, any) bool { n++; return true })
		return n
	}
	for i, want := range []int{1, 0} {
		if _, err := r.Reconcile(context.Background(), reqOf(inc)); err != nil {
			t.Fatal(err)
		}
		if held() != want {
			t.Errorf("pass %d: %d incidents remembered, want %d", i, held(), want)
		}
		if i == 0 {
			if err := kube.Delete(context.Background(), inc); err != nil {
				t.Fatal(err)
			}
		}
	}
}
