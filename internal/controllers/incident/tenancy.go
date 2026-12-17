package incident

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	prv1 "github.com/krateo-platformops/provider-runtime/apis/common/v1"

	"github.com/krateo-platformops/incident-provider/apis/incident/v1alpha1"
)

// Tenancy says which incidents are tenants' and what identity their checks run under.
//
// The Incident's own metadata.namespace decides, nothing the incident says about itself: an
// incident in a namespace not in Platform is a tenant incident. A tenant incident runs only the
// scripts of spec.confinedHowToFix, under a service account that can read its own namespace and
// nothing else. There is no fallback to the platform identity: a run that cannot get the confined
// identity does not happen.
//
// Invariant 1: Platform holds nothing but the namespace alert-provider itself lives in (the
// release namespace by default) until alert-provider is given the same list. Listing a namespace
// here that alert-provider does not treat as its home makes the two disagree about where a tenant's
// scripts are written.
//
// Invariant 2: text a tenant can read (an incident's lastChecks output, the ChecksUnknown message,
// an Event, a reanalysis feedback) is only ever made from a run under the confined identity. See
// confinedRun.
type Tenancy struct {
	// Platform is the namespaces whose incidents run under the platform check identity.
	Platform []string
	// GroupPrefix, when not empty, adds the Group GroupPrefix+<namespace> to the subjects of the
	// RoleBinding in each tenant namespace.
	GroupPrefix string
	// Grace is how long a tenant namespace's identity is kept after its last live incident with
	// confined scripts.
	Grace time.Duration
}

// Tenant reports whether an incident in namespace ns is a tenant incident.
func (t Tenancy) Tenant(ns string) bool {
	return !slices.Contains(t.Platform, ns)
}

// Group is the extra subject group of tenant namespace ns, or "" when there is none.
func (t Tenancy) Group(ns string) string {
	if t.GroupPrefix == "" {
		return ""
	}
	return t.GroupPrefix + ns
}

const (
	// ServiceAccountPrefix starts the name of every tenant check service account.
	ServiceAccountPrefix = "incident-check-ns-"
	// maxServiceAccountName keeps the name a valid label value as well as a name.
	maxServiceAccountName = 63
	hashLen               = 8

	// BindingName is the name of the RoleBinding in each tenant namespace.
	BindingName = "incident-check"

	// labelTenantNamespace and annotationTenantNamespace record which namespace a tenant service
	// account stands for: its name cannot always say (it is hashed when the namespace name is
	// long).
	annotationTenantNamespace = "observability.krateo.io/tenant-namespace"
	// labelIdentity marks every object the controller makes for tenant identities.
	labelIdentity  = "observability.krateo.io/check-identity"
	identityTenant = "tenant"
)

// ServiceAccountName is the name of the service account whose rights are those of tenant
// namespace ns. It is "incident-check-ns-<ns>" when that fits in 63 characters; otherwise the start
// of that name, cut so that, a dash and 8 hex digits of the SHA-256 of the whole namespace name
// make 63. It is deterministic: the same namespace always gets the same name, and two namespaces
// that share a long prefix get different ones.
func ServiceAccountName(ns string) string {
	full := ServiceAccountPrefix + ns
	if len(full) <= maxServiceAccountName {
		return full
	}
	sum := sha256.Sum256([]byte(ns))
	keep := maxServiceAccountName - 1 - hashLen
	prefix := strings.TrimRight(full[:keep], "-.")
	return prefix + "-" + hex.EncodeToString(sum[:])[:hashLen]
}

// hasScripts reports whether h carries any script.
func hasScripts(h *v1alpha1.HowToFix) bool {
	return h != nil && (h.Precondition != "" || h.Apply != "" || h.Verify != "" || h.Rollback != "")
}

// howToFixOf is the fix the controller runs for inc: spec.confinedHowToFix for a tenant incident,
// status.howToFix for a platform one. nil when the incident has none, or when it is refused.
func (t Tenancy) howToFixOf(inc *v1alpha1.Incident) *v1alpha1.HowToFix {
	if refusal(t, inc) != nil {
		return nil
	}
	if t.Tenant(inc.Namespace) {
		return inc.Spec.ConfinedHowToFix
	}
	return inc.Status.HowToFix
}

// refused is why an incident's scripts do not run, or nil.
type refused struct {
	reason  prv1.ConditionReason
	message string
}

// refusal says why inc's scripts are refused: they are in the field of the other kind of
// namespace. nil when they are not.
func refusal(t Tenancy, inc *v1alpha1.Incident) *refused {
	if t.Tenant(inc.Namespace) {
		if hasScripts(inc.Status.HowToFix) {
			return &refused{v1alpha1.ReasonTenantScriptsNotConfined,
				"the incident is in tenant namespace " + inc.Namespace + " and carries scripts in status.howToFix: " +
					"only spec.confinedHowToFix runs there, under an identity that reads this namespace only; no script runs"}
		}
		return nil
	}
	if hasScripts(inc.Spec.ConfinedHowToFix) {
		return &refused{v1alpha1.ReasonPlatformScriptsConfined,
			"the incident is in platform namespace " + inc.Namespace + " and carries scripts in spec.confinedHowToFix: " +
				"no confined identity exists for a platform namespace, and its scripts belong in status.howToFix; no script runs"}
	}
	return nil
}
