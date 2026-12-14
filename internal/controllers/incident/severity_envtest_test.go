//go:build integration

package incident

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// setSeverity writes status.severity as a raw status merge patch, the way another writer that does
// not share this module's Go types would.
func setSeverity(ctx context.Context, t *testing.T, kube client.Client, inc *v1alpha1.Incident, value string) error {
	t.Helper()
	patch := client.RawPatch(types.MergePatchType, []byte(`{"status":{"severity":"`+value+`"}}`))
	return kube.Status().Patch(ctx, get(ctx, t, kube, inc), patch)
}

// TestSeverityValidationEnvtest: status.severity takes exactly Critical, High, Medium and Low, and
// has no default.
func TestSeverityValidationEnvtest(t *testing.T) {
	ctx, kube, _ := startEnvtest(t)

	for _, ok := range []string{"Critical", "High", "Medium", "Low"} {
		inc := newEnvIncident(ctx, t, kube, "sev-"+strings.ToLower(ok), nil)
		if err := setSeverity(ctx, t, kube, inc, ok); err != nil {
			t.Errorf("severity %q refused: %v", ok, err)
			continue
		}
		if got := get(ctx, t, kube, inc).Status.Severity; string(got) != ok {
			t.Errorf("severity = %q, want %q", got, ok)
		}
	}
	for _, bad := range []string{"critical", "Urgent", ""} {
		inc := newEnvIncident(ctx, t, kube, "bad-"+strings.ToLower(bad)+"x", nil)
		if err := setSeverity(ctx, t, kube, inc, bad); err == nil {
			t.Errorf("severity %q accepted, want it refused", bad)
		}
		if got := get(ctx, t, kube, inc).Status.Severity; got != "" {
			t.Errorf("a refused severity %q left %q", bad, got)
		}
	}

	t.Run("absent is accepted and gets no default", func(t *testing.T) {
		inc := newEnvIncident(ctx, t, kube, "sev-absent", nil)
		writeStatus(ctx, t, kube, inc, func(st *v1alpha1.IncidentStatus) { st.State = v1alpha1.StateAnalyzing })
		if got := get(ctx, t, kube, inc).Status.Severity; got != "" {
			t.Errorf("severity = %q, want none", got)
		}
	})
}

// TestSeverityPreservedEnvtest: an incident whose status.severity another writer set keeps it
// across the controller's own status writes.
func TestSeverityPreservedEnvtest(t *testing.T) {
	ctx, kube, _ := startEnvtest(t)

	inc := newEnvIncident(ctx, t, kube, "keeps-severity", nil)
	openWith(ctx, t, kube, inc, "v1")
	if err := setSeverity(ctx, t, kube, inc, "High"); err != nil {
		t.Fatal(err)
	}
	isServed := func(c prv1.Condition) bool {
		return c.Status == metav1.ConditionFalse && c.Reason == v1alpha1.ReasonServed
	}
	// The controller's first status write: the ApplyActionStale condition.
	waitFor(ctx, t, kube, inc, "False, Served", isServed)
	if got := get(ctx, t, kube, inc).Status.Severity; got != v1alpha1.SeverityHigh {
		t.Fatalf("severity = %q after the controller's first status write, want High", got)
	}

	// A second one: the flip to stale.
	time.Sleep(1100 * time.Millisecond)
	setServed(ctx, t, kube, map[string]bool{"v1": false})
	waitFor(ctx, t, kube, inc, "True", func(c prv1.Condition) bool { return c.Status == metav1.ConditionTrue })
	if got := get(ctx, t, kube, inc).Status.Severity; got != v1alpha1.SeverityHigh {
		t.Errorf("severity = %q after the controller's stale write, want High", got)
	}

	// The writer's own later status write, which carries the field, changes nothing else of it.
	writeStatus(ctx, t, kube, inc, func(st *v1alpha1.IncidentStatus) { st.Report = "r" })
	if got := get(ctx, t, kube, inc).Status.Severity; got != v1alpha1.SeverityHigh {
		t.Errorf("severity = %q after a writer's status update, want High", got)
	}
}
