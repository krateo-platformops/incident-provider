//go:build integration

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/krateo-platformops/plumbing/kubeutil/event"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"
	"github.com/krateo-platformops/provider-runtime/pkg/meta"
	"github.com/krateo-platformops/provider-runtime/pkg/reconciler"
	"github.com/krateo-platformops/provider-runtime/pkg/resource"
	"github.com/krateo-platformops/provider-runtime/pkg/tracing"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"

	"github.com/krateo-platformops/incident-provider/apis"
	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// faultClient injects API errors into the client the reconciler uses.
type faultClient struct {
	client.Client
	update       func(client.Object) error
	statusUpdate func(client.Object) error
}

func (f faultClient) Update(ctx context.Context, o client.Object, opts ...client.UpdateOption) error {
	if f.update != nil {
		if err := f.update(o); err != nil {
			return err
		}
	}
	return f.Client.Update(ctx, o, opts...)
}

func (f faultClient) Status() client.SubResourceWriter {
	return faultStatus{f.Client.Status(), f.statusUpdate}
}

type faultStatus struct {
	client.SubResourceWriter
	update func(client.Object) error
}

func (f faultStatus) Update(ctx context.Context, o client.Object, opts ...client.SubResourceUpdateOption) error {
	if f.update != nil {
		if err := f.update(o); err != nil {
			return err
		}
	}
	return f.SubResourceWriter.Update(ctx, o, opts...)
}

type faultManager struct {
	manager.Manager
	c client.Client
}

func (m faultManager) GetClient() client.Client { return m.c }

func conflict() error {
	return apierrors.NewConflict(schema.GroupResource{Group: "incident.krateo.io", Resource: "incidents"}, "x", errors.New("the object has been modified"))
}

type warnRecorder struct {
	mu sync.Mutex
	w  []string
}

func (w *warnRecorder) Event(_ runtime.Object, e event.Event) {
	if e.Type == event.TypeWarning {
		w.mu.Lock()
		w.w = append(w.w, string(e.Reason)+": "+e.Message)
		w.mu.Unlock()
	}
}

// siteSpec is one reconciler path and the injection that makes exactly it fail with err.
type siteSpec struct {
	step      string // the k8s.conflict step the PR records
	debugOnly bool   // site exists in v1.22.0 and requeues already; only the log level changed
	deleting  bool
	orphan    bool
	// build returns the external client, finalizer fault and client faults.
	build func(err error) (ext reconciler.ExternalClientFns, connectErr error, finAdd, finRemove error, fc func(*faultClient))
}

func exists(up bool) func(context.Context, resource.Managed) (reconciler.ExternalObservation, error) {
	return func(_ context.Context, mg resource.Managed) (reconciler.ExternalObservation, error) {
		mg.SetConditions(prv1.Available())
		return reconciler.ExternalObservation{ResourceExists: true, ResourceUpToDate: up}, nil
	}
}
func absent(_ context.Context, mg resource.Managed) (reconciler.ExternalObservation, error) {
	mg.SetConditions(prv1.Unavailable())
	return reconciler.ExternalObservation{ResourceExists: false}, nil
}
func ok(context.Context, resource.Managed) error { return nil }

func sites() map[string]siteSpec {
	return map[string]siteSpec{
		"Connect": {step: "connect", debugOnly: true, build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: exists(true), CreateFn: ok, UpdateFn: ok, DeleteFn: ok}, err, nil, nil, nil
		}},
		"Observe": {step: "observe", debugOnly: true, build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: func(context.Context, resource.Managed) (reconciler.ExternalObservation, error) {
				return reconciler.ExternalObservation{}, err
			}, CreateFn: ok, UpdateFn: ok, DeleteFn: ok}, nil, nil, nil, nil
		}},
		"FinalizerAdd": {step: "finalizer", debugOnly: true, build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: exists(true), CreateFn: ok, UpdateFn: ok, DeleteFn: ok}, nil, err, nil, nil
		}},
		"FinalizerRemove": {step: "finalizer", debugOnly: true, deleting: true, build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: absent, CreateFn: ok, UpdateFn: ok, DeleteFn: ok}, nil, nil, err, nil
		}},
		"FinalizerRemoveOrphan": {step: "finalizer", debugOnly: true, deleting: true, orphan: true, build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: exists(true), CreateFn: ok, UpdateFn: ok, DeleteFn: ok}, nil, nil, err, nil
		}},
		"CreatePending": {step: "create_pending", debugOnly: true, build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: absent, CreateFn: ok, UpdateFn: ok, DeleteFn: ok}, nil, nil, nil, func(f *faultClient) {
				f.update = func(o client.Object) error {
					if !meta.GetExternalCreatePending(o).IsZero() {
						return err
					}
					return nil
				}
			}
		}},
		"Create": {step: "create", debugOnly: true, build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: absent, CreateFn: func(context.Context, resource.Managed) error { return err }, UpdateFn: ok, DeleteFn: ok}, nil, nil, nil, nil
		}},
		"Update": {step: "update", build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: exists(false), CreateFn: ok, DeleteFn: ok,
				UpdateFn: func(context.Context, resource.Managed) error { return err }}, nil, nil, nil, nil
		}},
		"Delete": {step: "delete", deleting: true, build: func(err error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: exists(true), CreateFn: ok, UpdateFn: ok,
				DeleteFn: func(context.Context, resource.Managed) error { return err }}, nil, nil, nil, nil
		}},
	}
}

func hasErrLevel(recs []record) []record {
	var out []record
	for _, r := range recs {
		if r.level >= slog.LevelError {
			out = append(out, r)
		}
	}
	return out
}

func TestConflictRequeueEnvtest(t *testing.T) {
	env := &envtest.Environment{ErrorIfCRDPathMissing: true,
		CRDDirectoryPaths: []string{filepath.Join("helm", "incident-provider-crds", "templates")}}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("cannot start envtest: %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	if err := apis.AddToScheme(clientgoscheme.Scheme); err != nil {
		t.Fatal(err)
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Metrics: metricsserver.Options{BindAddress: "0"}, HealthProbeBindAddress: "0"})
	if err != nil {
		t.Fatal(err)
	}
	real, err := client.New(cfg, client.Options{Scheme: clientgoscheme.Scheme})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	var seq int
	newIncident := func(deleting, orphan bool) string {
		seq++
		name := fmt.Sprintf("conf-%d", seq)
		inc := &v1alpha1.Incident{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec: v1alpha1.IncidentSpec{AlertRef: v1alpha1.AlertRef{Name: "a", Namespace: "default"}, Prompt: "p", Trigger: "alert"}}
		if deleting {
			inc.Finalizers = []string{"test/hold"}
		}
		if orphan {
			inc.Annotations = map[string]string{meta.AnnotationKeyDeletionPolicy: meta.DeletionPolicyOrphan}
		}
		if err := real.Create(ctx, inc); err != nil {
			t.Fatal(err)
		}
		if deleting {
			if err := real.Delete(ctx, inc); err != nil {
				t.Fatal(err)
			}
		}
		return name
	}

	// run drives one reconcile pass with err injected at the site, and reports what it left.
	type outcome struct {
		res   reconcile.Result
		err   error
		recs  []record
		steps []string
		synced prv1.Condition
		warnings []string
	}
	run := func(t *testing.T, s siteSpec, injected error) outcome {
		var mu sync.Mutex
		var recs []record
		log := logging.NewSlogLogger(*slog.New(recorder{mu: &mu, recs: &recs}))
		sr := tracetest.NewSpanRecorder()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
		ext, connErr, finAdd, finRem, fc := s.build(injected)
		fcl := &faultClient{Client: real}
		if fc != nil {
			fc(fcl)
		}
		wr := &warnRecorder{}
		name := newIncident(s.deleting, s.orphan)
		fin := resource.FinalizerFns{
			AddFinalizerFn: func(ctx context.Context, o resource.Object) error {
				if finAdd != nil {
					return finAdd
				}
				return resource.NewAPIFinalizer(real, "test/fin").AddFinalizer(ctx, o)
			},
			RemoveFinalizerFn: func(ctx context.Context, o resource.Object) error {
				if finRem != nil {
					return finRem
				}
				return nil
			},
		}
		r := reconciler.NewReconciler(faultManager{mgr, fcl}, resource.ManagedKind(v1alpha1.IncidentGroupVersionKind),
			reconciler.WithExternalConnecter(reconciler.ExternalConnectorFn(func(context.Context, resource.Managed) (reconciler.ExternalClient, error) {
				if connErr != nil {
					return nil, connErr
				}
				return ext, nil
			})),
			reconciler.WithFinalizer(fin), reconciler.WithRecorder(wr), reconciler.WithLogger(log), reconciler.WithTracerProvider(tp),
			reconciler.WithTimeout(20*time.Second), reconciler.WithPollInterval(time.Minute))
		res, rerr := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKey{Namespace: "default", Name: name}})
		got := &v1alpha1.Incident{}
		out := outcome{res: res, err: rerr}
		if err := real.Get(ctx, client.ObjectKey{Namespace: "default", Name: name}, got); err == nil {
			out.synced = got.GetCondition(prv1.TypeSynced)
		}
		out.warnings = wr.w
		mu.Lock()
		out.recs = append(out.recs, recs...)
		mu.Unlock()
		for _, sp := range sr.Ended() {
			for _, ev := range sp.Events() {
				if ev.Name == "k8s.conflict" {
					for _, a := range ev.Attributes {
						if string(a.Key) == "provider_runtime.step" {
							out.steps = append(out.steps, a.Value.AsString())
						}
					}
				}
			}
		}
		return out
	}

	t.Run("check1: update conflict requeues, no ReconcileError, no ERROR", func(t *testing.T) {
		for _, name := range []string{"Update", "Delete"} {
			s := sites()[name]
			o := run(t, s, conflict())
			t.Logf("%s: res=%+v err=%v synced=%+v errRecords=%v steps=%v warnings=%v", name, o.res, o.err, o.synced, hasErrLevel(o.recs), o.steps, o.warnings)
			if o.err != nil {
				t.Errorf("%s: Reconcile returned %v, want nil (a nil-error requeue)", name, o.err)
			}
			if o.synced.Reason == prv1.ReasonReconcileError {
				t.Errorf("%s: Synced is ReconcileError: %+v", name, o.synced)
			}
			if e := hasErrLevel(o.recs); len(e) > 0 {
				t.Errorf("%s: %d ERROR record(s), first %q %s", name, len(e), e[0].msg, e[0].attrs)
			}
			if len(o.warnings) > 0 {
				t.Errorf("%s: Warning events %v, want none", name, o.warnings)
			}
		}
	})

	t.Run("check2: seven sites log the conflict at Debug", func(t *testing.T) {
		for name, s := range sites() {
			if !s.debugOnly {
				continue
			}
			o := run(t, s, conflict())
			t.Logf("%s: res=%+v err=%v errRecords=%d", name, o.res, o.err, len(hasErrLevel(o.recs)))
			if o.err != nil {
				t.Errorf("%s: err %v", name, o.err)
			}
			if e := hasErrLevel(o.recs); len(e) > 0 {
				t.Errorf("%s: %d ERROR record(s), first %q", name, len(e), e[0].msg)
			}
			var debug bool
			for _, r := range o.recs {
				if r.level == slog.LevelDebug && strings.Contains(strings.ToLower(r.msg), "conflict") {
					debug = true
				}
			}
			if !debug {
				t.Errorf("%s: no Debug record naming the conflict", name)
			}
		}
	})

	t.Run("check3: step attribute takes update and delete", func(t *testing.T) {
		var have []string
		for _, s := range tracing.Steps() {
			have = append(have, string(s))
		}
		for _, want := range []string{"update", "delete"} {
			if !slices.Contains(have, want) {
				t.Errorf("tracing.Steps() has no %q: %v", want, have)
			}
			s := sites()[strings.ToUpper(want[:1])+want[1:]]
			o := run(t, s, conflict())
			t.Logf("%s: k8s.conflict steps=%v", want, o.steps)
			if !slices.Contains(o.steps, want) {
				t.Errorf("no k8s.conflict event with step %q on the root span (got %v)", want, o.steps)
			}
		}
	})

	t.Run("check4: a status-write conflict is still an error", func(t *testing.T) {
		s := sites()["Observe"]
		s.build = func(error) (reconciler.ExternalClientFns, error, error, error, func(*faultClient)) {
			return reconciler.ExternalClientFns{ObserveFn: exists(true), CreateFn: ok, UpdateFn: ok, DeleteFn: ok}, nil, nil, nil,
				func(f *faultClient) { f.statusUpdate = func(client.Object) error { return conflict() } }
		}
		o := run(t, s, nil)
		t.Logf("status conflict: res=%+v err=%v steps=%v", o.res, o.err, o.steps)
		if o.err == nil {
			t.Fatalf("Reconcile returned nil for a status-write conflict, want the error")
		}
		if !apierrors.IsConflict(errors.Unwrap(o.err)) && !strings.Contains(o.err.Error(), "conflict") && !strings.Contains(o.err.Error(), "modified") {
			t.Errorf("error %v does not carry the conflict", o.err)
		}
	})
}
