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

// The same for the closed-reason policy: what the chart renders and what the controller computes
// from the live object must agree, or the annotation is never believed. Without writers the chart
// renders no policy and gives the controller no fingerprints (it believes nothing). Skipped without helm.
func TestClosedReasonChartFingerprintsMatchTheControllers(t *testing.T) {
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
	for _, writers := range []string{"", "{system:serviceaccount:obs:krateo-alert-provider}", "{system:serviceaccount:obs:a,system:serviceaccount:obs:b}"} {
		args := []string{"template", "ip", chart, "--kube-version", "1.36.0", "-s", "templates/closedreason.yaml", "-s", "templates/deployment.yaml"}
		if writers != "" {
			args = append(args, "--set", "closedReason.writers="+writers)
		} else {
			// Helm answers "could not find template" for a file that renders nothing: with no writers that is the proof that the chart
			// installs no policy. The deployment is then rendered on its own, for the empty fingerprints below.
			if out, err := exec.Command(helm, args...).CombinedOutput(); err == nil || !strings.Contains(string(out), "could not find template templates/closedreason.yaml") {
				t.Fatalf("no writers: templates/closedreason.yaml must render nothing, got err=%v: %s", err, out)
			}
			args = []string{"template", "ip", chart, "--kube-version", "1.36.0", "-s", "templates/deployment.yaml"}
		}
		out, err := exec.Command(helm, args...).CombinedOutput()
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
				if strings.Contains(l, "name: INCIDENT_PROVIDER_CLOSED_REASON_POLICY_HASH") {
					envP = val()
				}
				if strings.Contains(l, "name: INCIDENT_PROVIDER_CLOSED_REASON_BINDING_HASH") {
					envB = val()
				}
			}
		}
		if writers == "" {
			if p.Name != "" || b.Name != "" {
				t.Errorf("no writers: the chart renders the policy %q or binding %q; it must render none", p.Name, b.Name)
			}
			if envP != "" || envB != "" {
				t.Errorf("no writers: the deployment gives the fingerprints %q, %q; it must give none", envP, envB)
			}
			continue
		}
		pf, bf := PolicyFingerprint(&p), BindingFingerprint(&b)
		if p.Annotations["observability.krateo.io/spec-hash"] != pf || b.Annotations["observability.krateo.io/spec-hash"] != bf {
			t.Errorf("writers %q: the annotations differ from the controller's fingerprints (policy %s vs %s, binding %s vs %s)",
				writers, p.Annotations["observability.krateo.io/spec-hash"], pf, b.Annotations["observability.krateo.io/spec-hash"], bf)
		}
		if envP != pf || envB != bf {
			t.Errorf("writers %q: env %s/%s, controller %s/%s", writers, envP, envB, pf, bf)
		}
	}
}
