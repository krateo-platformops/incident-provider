//go:build integration

package incident

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/krateo-platformops/plumbing/kubeutil/event"
	"github.com/krateo-platformops/provider-runtime/pkg/logging"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// TestTenantApplyRecordsEnvtest runs the output record of a tenant IncidentApply against a real API
// server: it is written in the records namespace, cut to MaxRecordOutput with a marker, rewritten
// on a second run, deleted with the object (Delete and the TTL path), and swept when its
// IncidentApply is gone without that.
func TestTenantApplyRecordsEnvtest(t *testing.T) {
	const records = "krateo-incident-records"
	env := &envtest.Environment{
		CRDInstallOptions: envtest.CRDInstallOptions{
			Paths: []string{filepath.Join("..", "..", "..", "helm", "incident-provider-crds", "templates", "observability.krateo.io_incidentapplies.yaml")},
		},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("cannot start envtest (set KUBEBUILDER_ASSETS, see make test-integration): %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.SchemeBuilder.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	kube, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, ns := range []string{records, "team-a", "krateo-system"} {
		if err := kube.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
			t.Fatal(err)
		}
	}
	newIA := func(ns, name string) *v1alpha1.IncidentApply {
		ia := &v1alpha1.IncidentApply{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: v1alpha1.IncidentApplySpec{IncidentRef: v1alpha1.IncidentRef{Name: "x"},
				RequestedBy: v1alpha1.Requester{Username: "alice"}},
		}
		if err := kube.Create(ctx, ia); err != nil {
			t.Fatal(err)
		}
		return ia
	}
	cfgApply := ApplyConfig{Tenancy: testTenancy, RecordsNamespace: records, Timeout: time.Minute, TTL: time.Hour}
	e := &applyExternal{kube: kube, reader: kube, cfg: cfgApply, pods: pods, log: logging.NewNopLogger(), rec: event.NewNopRecorder(), now: time.Now}
	record := func(ia *v1alpha1.IncidentApply) (*corev1.ConfigMap, error) {
		cm := &corev1.ConfigMap{}
		err := kube.Get(ctx, client.ObjectKey{Namespace: records, Name: recordName(ia)}, cm)
		return cm, err
	}

	// Write, and cap: output larger than MaxRecordOutput keeps its end and says it was cut.
	ia := newIA("team-a", "apply-1")
	big := strings.Repeat("x", 3*MaxRecordOutput) + "THE-END"
	if err := e.writeRecord(ctx, ia, big); err != nil {
		t.Fatal(err)
	}
	cm, err := record(ia)
	if err != nil {
		t.Fatal(err)
	}
	out := cm.Data["output"]
	if len(out) > MaxRecordOutput+len(truncatedMarker) || !strings.HasSuffix(out, truncatedMarker) || !strings.Contains(out, "THE-END") {
		t.Errorf("record not capped as documented: %d bytes, suffix %q", len(out), out[max(0, len(out)-40):])
	}
	// A second run of the same object rewrites it.
	if err := e.writeRecord(ctx, ia, "short"); err != nil {
		t.Fatal(err)
	}
	if cm, _ = record(ia); cm.Data["output"] != "short" {
		t.Errorf("the record was not rewritten: %q", cm.Data["output"])
	}

	// Cleanup 1: Delete (the finalizer path) and the TTL path both call deleteRecord.
	if err := e.deleteRecord(ctx, ia); err != nil {
		t.Fatal(err)
	}
	if _, err := record(ia); !apierrors.IsNotFound(err) {
		t.Errorf("the record must be deleted with its object, got %v", err)
	}

	// Cleanup 2: the sweep deletes the record of an IncidentApply that is gone, and keeps a live one's.
	gone, live := newIA("team-a", "apply-gone"), newIA("team-a", "apply-live")
	for _, ia := range []*v1alpha1.IncidentApply{gone, live} {
		if err := e.writeRecord(ctx, ia, "output of "+ia.Name); err != nil {
			t.Fatal(err)
		}
	}
	// A record whose name is reused by a new object (another UID) is an orphan too.
	if err := kube.Delete(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if err := NewRecordSweeper(kube, kube, records, logging.NewNopLogger()).Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := record(gone); !apierrors.IsNotFound(err) {
		t.Errorf("the record of a deleted IncidentApply must be swept, got %v", err)
	}
	if _, err := record(live); err != nil {
		t.Errorf("the record of a live IncidentApply must stay: %v", err)
	}
}
