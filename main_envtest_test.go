//go:build integration

package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/krateo-platformops/provider-runtime/pkg/controller"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"
	"github.com/krateo-platformops/provider-runtime/pkg/ratelimiter"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
	"github.com/krateo-platformops/incident-provider/internal/controllers/common/option"
	"github.com/krateo-platformops/incident-provider/internal/controllers/incident"
)

// record is one log line the process' controllers wrote.
type record struct {
	level slog.Level
	msg   string
	attrs string
}

// recorder is a slog handler that keeps every record, Debug included.
type recorder struct {
	mu    *sync.Mutex
	recs  *[]record
	attrs []slog.Attr // from WithAttrs: the request a controller logs for
}

func (recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var attrs []string
	for _, a := range r.attrs {
		attrs = append(attrs, a.String())
	}
	rec.Attrs(func(a slog.Attr) bool { attrs = append(attrs, a.String()); return true })
	*r.recs = append(*r.recs, record{rec.Level, rec.Message, strings.Join(attrs, " ")})
	return nil
}
func (r recorder) WithAttrs(a []slog.Attr) slog.Handler {
	r.attrs = append(append([]slog.Attr(nil), r.attrs...), a...)
	return r
}
func (r recorder) WithGroup(string) slog.Handler { return r }

// TestTheProcessManagerStartsEnvtest starts the manager the process runs, not one the test builds:
// from 0.15.0 to 0.17.1 it could not be created, while every test with its own manager passed.
// It then reconciles an Incident, so the controllers are the ones that run too, and retires a
// Resolved one past its retention while reading every line the controllers log. One process runs one
// manager (a controller name is registered once per process), so both checks share it.
func TestTheProcessManagerStartsEnvtest(t *testing.T) {
	env := &envtest.Environment{ErrorIfCRDPathMissing: true,
		CRDDirectoryPaths: []string{filepath.Join("helm", "incident-provider-crds", "templates")}}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("cannot start envtest (set KUBEBUILDER_ASSETS, see make test-integration): %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	var mu sync.Mutex
	var recs []record
	snapshot := func() []record {
		mu.Lock()
		defer mu.Unlock()
		return append([]record(nil), recs...)
	}

	const checks = "default"
	const retention = 10 * time.Second
	o := option.ControllerOptions{Timeout: 30 * time.Second, Options: controller.Options{Logger: logging.NewSlogLogger(*slog.New(recorder{mu: &mu, recs: &recs})),
		MaxConcurrentReconciles: 1, PollInterval: time.Second, GlobalRateLimiter: ratelimiter.NewGlobal(100)}}
	pods := incident.CheckPods{Namespace: checks, Template: corev1.PodSpec{}, Timeout: time.Minute, Tenancy: incident.Tenancy{Platform: []string{"default", "demo", "krateo-system"}, Grace: time.Hour}}
	mgr, err := newManager(cfg, runOptions{syncPeriod: time.Hour, metricsAddr: "0", probeAddr: "0", checksNamespace: checks,
		incident: incident.Options{Controller: o, Pods: pods, Checks: incident.Config{SettleWindow: time.Minute,
			CheckTimeout: time.Minute, AlertGoneGrace: time.Second, Retention: retention, Tenancy: incident.Tenancy{Platform: []string{"default", "demo", "krateo-system"}, Grace: time.Hour}}},
		apply: incident.ApplyOptions{Controller: o, Pods: pods, Applies: incident.ApplyConfig{Timeout: time.Minute,
			TTL: time.Hour, CredentialsNamespace: checks, Tenancy: incident.Tenancy{Platform: []string{"default", "demo", "krateo-system"}, Grace: time.Hour}}}})
	if err != nil {
		t.Fatalf("the process' manager cannot be created: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("the manager stopped with %v", err)
		}
	})
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		t.Fatal("the caches did not sync")
	}

	t.Run("an incident closed in spec reaches Closed", func(t *testing.T) {
		inc := &v1alpha1.Incident{ObjectMeta: metav1.ObjectMeta{Name: "probe", Namespace: "default"},
			Spec: v1alpha1.IncidentSpec{AlertRef: v1alpha1.AlertRef{Name: "a", Namespace: "default"}, Prompt: "p", Trigger: "alert"}}
		c := mgr.GetClient()
		if err := c.Create(ctx, inc); err != nil {
			t.Fatal(err)
		}
		inc.Status.State = v1alpha1.StateOpen
		if err := c.Status().Update(ctx, inc); err != nil {
			t.Fatal(err)
		}
		inc.Spec.Closed = true
		if err := c.Update(ctx, inc); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			got := &v1alpha1.Incident{}
			if err := mgr.GetAPIReader().Get(ctx, types.NamespacedName{Namespace: "default", Name: "probe"}, got); err != nil {
				t.Fatal(err)
			}
			if got.Status.State == v1alpha1.StateClosed {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the incident closed in spec is still %q", got.Status.State)
			}
			time.Sleep(200 * time.Millisecond)
		}

	})

	t.Run("a retention deletion logs no ERROR", func(t *testing.T) {
		// The first subtest races the controllers with its own writes, and the conflicts that causes are
		// its own: read only what is logged from here on.
		before := len(snapshot())
		c := mgr.GetClient()
		key := types.NamespacedName{Namespace: "default", Name: "retained"}
		inc := &v1alpha1.Incident{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: v1alpha1.IncidentSpec{AlertRef: v1alpha1.AlertRef{Name: "a", Namespace: "default"}, Prompt: "p", Trigger: "alert"}}
		if err := c.Create(ctx, inc); err != nil {
			t.Fatal(err)
		}
		// The Incident controller is already reconciling the new object, so the write can conflict.
		if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if err := mgr.GetAPIReader().Get(ctx, key, inc); err != nil {
				return err
			}
			inc.Status.State = v1alpha1.StateResolved
			inc.Status.Resolution = &v1alpha1.Resolution{By: v1alpha1.ResolvedByVerify, At: metav1.NewTime(time.Now()).Rfc3339Copy()}
			return c.Status().Update(ctx, inc)
		}); err != nil {
			t.Fatal(err)
		}

		deadline := time.Now().Add(60 * time.Second)
		for {
			err := mgr.GetAPIReader().Get(ctx, key, &v1alpha1.Incident{})
			if apierrors.IsNotFound(err) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if time.Now().After(deadline) {
				t.Fatal("the Resolved incident was not deleted after its retention")
			}
			time.Sleep(200 * time.Millisecond)
		}

		// The deletion event reaches the Incident controller, which finds the object gone.
		var gone bool
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end) && !gone; time.Sleep(200 * time.Millisecond) {
			// Only records after the first subtest, and only the one that names the retained request: the
			// Closed incident of the first subtest passes its retention too and logs the same line.
			for _, r := range snapshot()[before:] {
				if r.level == slog.LevelDebug && strings.Contains(r.msg, "Managed resource is gone") &&
					strings.Contains(r.attrs, "default/retained") {
					gone = true
				}
			}
		}
		if !gone {
			all := snapshot()
			t.Fatalf("control failed: no Debug \"Managed resource is gone\" naming default/retained among %d records; the recorder or the NotFound path does not work: %v", len(all), all)
		}
		// Let anything late arrive before reading the errors.
		time.Sleep(3 * time.Second)
		for _, r := range snapshot()[before:] {
			if r.level >= slog.LevelError {
				t.Errorf("ERROR record logged for a retention deletion: %q %s", r.msg, r.attrs)
			}
		}

	})
}
