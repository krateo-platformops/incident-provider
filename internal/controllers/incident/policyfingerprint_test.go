package incident

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"sigs.k8s.io/yaml"
)

// The chart computes the fingerprints of its policy and binding in Helm, the controller computes
// them from the live objects in Go. They must agree on what the chart renders, or every tenant run
// is refused as drifted. Skipped without helm.
func TestChartFingerprintsMatchTheControllers(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm is not installed")
	}
	dir := t.TempDir()
	if out, err := exec.Command("cp", "-R", filepath.Join("..", "..", "..", "helm", "incident-provider"), dir).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	chart := filepath.Join(dir, "incident-provider")
	cy, _ := os.ReadFile(filepath.Join(chart, "Chart.yaml"))
	if err := os.WriteFile(filepath.Join(chart, "Chart.yaml"), []byte(strings.ReplaceAll(string(cy), "CHART_VERSION", "0.0.0")), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"", "acme:incident:"} {
		out, err := exec.Command(helm, "template", "ip", chart, "--kube-version", "1.36.0",
			"--set", "checks.tenant.subjectGroupPrefix="+prefix, "-s", "templates/admission.yaml", "-s", "templates/deployment.yaml").CombinedOutput()
		if err != nil {
			t.Fatalf("helm template: %v: %s", err, out)
		}
		var p admissionregistrationv1.ValidatingAdmissionPolicy
		var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
		var envP, envB string
		for _, doc := range strings.Split(string(out), "\n---\n") {
			switch {
			case strings.Contains(doc, "\nkind: ValidatingAdmissionPolicyBinding"):
				if err := yaml.Unmarshal([]byte(doc), &b); err != nil {
					t.Fatal(err)
				}
			case strings.Contains(doc, "\nkind: ValidatingAdmissionPolicy"):
				if err := yaml.Unmarshal([]byte(doc), &p); err != nil {
					t.Fatal(err)
				}
			}
			lines := strings.Split(doc, "\n")
			for i, l := range lines {
				val := func() string {
					return strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i+1]), "value:")), `"`)
				}
				if strings.Contains(l, "name: INCIDENT_PROVIDER_TENANT_POLICY_HASH") {
					envP = val()
				}
				if strings.Contains(l, "name: INCIDENT_PROVIDER_TENANT_BINDING_HASH") {
					envB = val()
				}
			}
		}
		if envP == "" || envB == "" {
			t.Fatalf("prefix %q: the deployment carries no fingerprints", prefix)
		}
		if got := PolicyFingerprint(&p); got != envP || p.Annotations["observability.krateo.io/spec-hash"] != envP {
			t.Errorf("prefix %q: policy fingerprint %s, env %s, annotation %s", prefix, got, envP, p.Annotations["observability.krateo.io/spec-hash"])
		}
		if got := BindingFingerprint(&b); got != envB || b.Annotations["observability.krateo.io/spec-hash"] != envB {
			t.Errorf("prefix %q: binding fingerprint %s, env %s", prefix, got, envB)
		}
	}
}
