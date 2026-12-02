//go:build integration

package incident

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

const (
	oldRuntimeFinalizer = "finalizer.managedresource.krateo.io"
	newRuntimeFinalizer = "managedresource.krateo.io/finalizer"
)

// TestFinalizerMigrationEnvtest: provider-runtime v1.28.0 swaps the old finalizer name for the
// qualified one on the first live pass. A live Incident created with the old name ends with only the
// new name, through exactly one metadata write, and is neither deleted nor re-created (same UID). A
// Closed incident is not reconciled by the runtime, so it keeps the old name, and deleting it must
// still complete, with either name.
func TestFinalizerMigrationEnvtest(t *testing.T) {
	ctx, kube, _ := startEnvtest(t)

	t.Run("a live Incident with the old name is migrated with one write", func(t *testing.T) {
		scheme := runtime.NewScheme()
		_ = clientgoscheme.AddToScheme(scheme)
		_ = v1alpha1.SchemeBuilder.AddToScheme(scheme)
		wc, err := client.NewWithWatch(envConfig, client.Options{Scheme: scheme})
		if err != nil {
			t.Fatal(err)
		}
		w, err := wc.Watch(ctx, &v1alpha1.IncidentList{}, client.InNamespace("demo"))
		if err != nil {
			t.Fatal(err)
		}
		defer w.Stop()

		var mu sync.Mutex
		var seen [][]string // each distinct finalizer list the incident was observed with
		var uids = map[string]bool{}
		var deleted bool
		go func() {
			for ev := range w.ResultChan() {
				inc, ok := ev.Object.(*v1alpha1.Incident)
				if !ok || inc.Name != "live-old-finalizer" {
					continue
				}
				mu.Lock()
				uids[string(inc.UID)] = true
				if ev.Type == watch.Deleted {
					deleted = true
				}
				if n := len(seen); n == 0 || !reflect.DeepEqual(seen[n-1], inc.Finalizers) {
					seen = append(seen, append([]string(nil), inc.Finalizers...))
				}
				mu.Unlock()
			}
		}()

		inc := &v1alpha1.Incident{
			ObjectMeta: metav1.ObjectMeta{Name: "live-old-finalizer", Namespace: "demo", Finalizers: []string{oldRuntimeFinalizer}},
			Spec: v1alpha1.IncidentSpec{
				AlertRef:    v1alpha1.AlertRef{Name: "widget-not-ready", Namespace: "demo"},
				Trigger:     v1alpha1.TriggerAlert,
				TriggeredAt: &metav1.Time{Time: time.Now()},
			},
		}
		if err := kube.Create(ctx, inc); err != nil {
			t.Fatal(err)
		}
		writeStatus(ctx, t, kube, inc, func(st *v1alpha1.IncidentStatus) { st.State = v1alpha1.StateOpen })
		eventually(t, "the old name is replaced by the new one", func() bool {
			f := get(ctx, t, kube, inc).Finalizers
			return len(f) == 1 && f[0] == newRuntimeFinalizer
		})
		// Nothing writes the finalizers again.
		holds(t, 3*poll, func() string {
			if f := get(ctx, t, kube, inc).Finalizers; len(f) != 1 || f[0] != newRuntimeFinalizer {
				return "finalizers changed again: " + join(f)
			}
			return ""
		})

		mu.Lock()
		defer mu.Unlock()
		want := [][]string{{oldRuntimeFinalizer}, {newRuntimeFinalizer}}
		if !reflect.DeepEqual(seen, want) {
			t.Errorf("finalizer lists observed = %v, want exactly %v (one metadata write)", seen, want)
		}
		if len(uids) != 1 || deleted {
			t.Errorf("incident re-created or deleted: uids=%v deleted=%v", uids, deleted)
		}
	})

	for _, name := range []string{oldRuntimeFinalizer, newRuntimeFinalizer} {
		t.Run("deleting a Closed incident carrying "+name+" completes", func(t *testing.T) {
			inc := newEnvIncident(ctx, t, kube, "closed-"+map[string]string{oldRuntimeFinalizer: "old", newRuntimeFinalizer: "new"}[name], nil)
			writeStatus(ctx, t, kube, inc, func(st *v1alpha1.IncidentStatus) { st.State = v1alpha1.StateOpen })
			patchSpec(ctx, t, kube, inc, `{"spec":{"closed":true}}`)
			eventually(t, "it turns Closed", func() bool { return get(ctx, t, kube, inc).Status.State == v1alpha1.StateClosed })
			eventually(t, "it leaves the manager's cache", func() bool {
				err := envMgr.GetCache().Get(ctx, client.ObjectKeyFromObject(inc), &v1alpha1.Incident{})
				return apierrors.IsNotFound(err)
			})
			// The runtime no longer reconciles it: plant the name under test.
			patchSpec(ctx, t, kube, inc, `{"metadata":{"finalizers":["`+name+`"]}}`)
			if f := get(ctx, t, kube, inc).Finalizers; len(f) != 1 || f[0] != name {
				t.Fatalf("finalizers = %v, want [%s]", f, name)
			}
			if err := kube.Delete(ctx, get(ctx, t, kube, inc)); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the Closed incident is gone", func() bool {
				return apierrors.IsNotFound(kube.Get(ctx, client.ObjectKeyFromObject(inc), &v1alpha1.Incident{}))
			})
		})
	}
}

func join(f []string) string { return strings.Join(f, ",") }
