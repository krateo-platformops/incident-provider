package incident

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The chart renders the policy that confines the controller's RoleBinding writes, and the controller
// refuses tenant runs when the live policy or binding is not that one. The comparison is a
// fingerprint: the SHA-256 of the JSON of every field that decides what the policy lets through,
// computed by the chart from what it renders (templates/_helpers.tpl, tenantPolicySpec and
// tenantBindingSpec) and here from the live object. Both sides marshal maps, so keys are sorted,
// and Go's encoder on both sides, so escaping is the same. A field the policy does not need and a
// live object carries (a paramKind, an audit annotation, a namespace selector, an excluded
// resource, a match resource on the binding) makes it differ.

// PolicyFingerprint returns the fingerprint of a live ValidatingAdmissionPolicy.
func PolicyFingerprint(p *admissionregistrationv1.ValidatingAdmissionPolicy) string {
	s := p.Spec
	spec := map[string]any{
		"failurePolicy": "",
		"matchPolicy":   "",
	}
	if s.FailurePolicy != nil {
		spec["failurePolicy"] = string(*s.FailurePolicy)
	}
	// What the policy must not have: each makes the fingerprint differ whatever the rest says.
	if s.ParamKind != nil {
		spec["paramKind"] = s.ParamKind.Kind
	}
	if len(s.AuditAnnotations) > 0 {
		spec["auditAnnotations"] = len(s.AuditAnnotations)
	}
	if mc := s.MatchConstraints; mc != nil {
		if mc.MatchPolicy != nil {
			spec["matchPolicy"] = string(*mc.MatchPolicy)
		}
		if !emptySelector(mc.NamespaceSelector) {
			spec["namespaceSelector"] = mc.NamespaceSelector
		}
		if !emptySelector(mc.ObjectSelector) {
			spec["objectSelector"] = mc.ObjectSelector
		}
		if len(mc.ExcludeResourceRules) > 0 {
			spec["excludeResourceRules"] = mc.ExcludeResourceRules
		}
		rules := []any{}
		for _, r := range mc.ResourceRules {
			if len(r.ResourceNames) > 0 {
				spec["resourceNames"] = r.ResourceNames
			}
			scope := ""
			if r.Scope != nil {
				scope = string(*r.Scope)
			}
			ops := []string{}
			for _, o := range r.Operations {
				ops = append(ops, string(o))
			}
			rules = append(rules, map[string]any{
				"apiGroups": nonNil(r.APIGroups), "apiVersions": nonNil(r.APIVersions),
				"operations": ops, "resources": nonNil(r.Resources), "scope": scope,
			})
		}
		spec["resourceRules"] = rules
	} else {
		spec["resourceRules"] = []any{}
	}
	conds := []any{}
	for _, c := range s.MatchConditions {
		conds = append(conds, map[string]any{"name": c.Name, "expression": c.Expression})
	}
	spec["matchConditions"] = conds
	vars := []any{}
	for _, v := range s.Variables {
		vars = append(vars, map[string]any{"name": v.Name, "expression": v.Expression})
	}
	spec["variables"] = vars
	vals := []any{}
	for _, v := range s.Validations {
		vals = append(vals, map[string]any{"expression": v.Expression, "message": v.Message})
		if v.MessageExpression != "" {
			spec["validationExtras"] = true
		}
	}
	spec["validations"] = vals
	return fingerprint(spec)
}

// BindingFingerprint returns the fingerprint of a live ValidatingAdmissionPolicyBinding.
func BindingFingerprint(b *admissionregistrationv1.ValidatingAdmissionPolicyBinding) string {
	actions := []string{}
	for _, a := range b.Spec.ValidationActions {
		actions = append(actions, string(a))
	}
	spec := map[string]any{"policyName": b.Spec.PolicyName, "validationActions": actions}
	if b.Spec.ParamRef != nil {
		spec["paramRef"] = b.Spec.ParamRef
	}
	if mr := b.Spec.MatchResources; mr != nil && (!emptySelector(mr.NamespaceSelector) || !emptySelector(mr.ObjectSelector) ||
		len(mr.ResourceRules) > 0 || len(mr.ExcludeResourceRules) > 0) {
		spec["matchResources"] = mr
	}
	return fingerprint(spec)
}

func emptySelector(s *metav1.LabelSelector) bool {
	return s == nil || len(s.MatchLabels) == 0 && len(s.MatchExpressions) == 0
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func fingerprint(spec map[string]any) string {
	b, err := json.Marshal(spec)
	if err != nil {
		// A map of strings and slices always marshals.
		panic(fmt.Sprintf("cannot fingerprint the admission policy: %v", err))
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
