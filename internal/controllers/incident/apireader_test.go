package incident

import (
	"context"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/krateo-platformops/plumbing/kubeutil/event"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"
	"github.com/krateo-platformops/provider-runtime/pkg/reconciler"
	"github.com/krateo-platformops/provider-runtime/pkg/resource"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

type apiReaderManager struct {
	manager.Manager
	c      client.Client
	s      *runtime.Scheme
	reader *countingReader
}

func (m apiReaderManager) GetClient() client.Client    { return m.c }
func (m apiReaderManager) GetScheme() *runtime.Scheme  { return m.s }
func (m apiReaderManager) GetAPIReader() client.Reader { return m.reader }

type countingReader struct {
	client.Reader
	gets int
}

func (r *countingReader) Get(ctx context.Context, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	r.gets++
	return r.Reader.Get(ctx, key, o, opts...)
}

// The reconciler is built with the live API reader: a status-write conflict reads the object once
// through it and says so in the error, so the last writer can be told from the log.
func TestReconcilerHasLiveAPIReader(t *testing.T) {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.SchemeBuilder.AddToScheme} {
		if err := add(s); err != nil {
			t.Fatal(err)
		}
	}
	inc := &v1alpha1.Incident{
		ObjectMeta: metav1.ObjectMeta{Name: "i-1", Namespace: "krateo-system", UID: "u-1", Finalizers: reconciler.FinalizerNames()[:1]},
		Spec:       v1alpha1.IncidentSpec{AlertRef: v1alpha1.AlertRef{Name: "a", Namespace: "krateo-system"}},
	}
	raw := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&v1alpha1.Incident{}).WithObjects(inc).Build()
	conflicting := interceptor.NewClient(raw, interceptor.Funcs{SubResourceUpdate: func(context.Context, client.Client, string, client.Object, ...client.SubResourceUpdateOption) error {
		return apierrors.NewConflict(schema.GroupResource{Group: "incident.krateo.io", Resource: "incidents"}, "i-1", nil)
	}})
	reader := &countingReader{Reader: raw}
	mgr := apiReaderManager{c: conflicting, s: s, reader: reader}

	conn := reconciler.ExternalConnectorFn(func(context.Context, resource.Managed) (reconciler.ExternalClient, error) {
		return reconciler.ExternalClientFns{
			ObserveFn: func(context.Context, resource.Managed) (reconciler.ExternalObservation, error) {
				return reconciler.ExternalObservation{ResourceExists: true, ResourceUpToDate: true}, nil
			},
		}, nil
	})
	r := newReconciler(mgr, conn, Config{PollInterval: time.Minute}, newLastRuns(), newSettleWindow(), logging.NewNopLogger(), event.NewNopRecorder(), 10*time.Second)

	_, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(inc)})
	if err == nil {
		t.Fatal("Reconcile returned nil; a status conflict must stay an error")
	}
	if reader.gets != 1 {
		t.Errorf("live API reads = %d, want 1 (the status conflict's description)", reader.gets)
	}
	if !strings.Contains(err.Error(), "live resourceVersion") {
		t.Errorf("error lacks the live description: %v", err)
	}
}
