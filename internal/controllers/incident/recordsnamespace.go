package incident

import (
	"fmt"
	"regexp"
	"slices"
)

// ValidateRecordsNamespace refuses a records namespace a tenant could write to or read: the release
// namespace, the checks namespace, a platform namespace, or one matching a pattern of the namespaces
// tenants get (checks.tenant.namespacePatterns). The chart refuses the same at render time; this is
// the controller's own check at start-up. Empty (no records) is valid.
func ValidateRecordsNamespace(records, release, checks string, platform, tenantPatterns []string) error {
	if records == "" {
		return nil
	}
	if release == "" {
		return fmt.Errorf("the release namespace is unknown, so the records namespace %q cannot be checked against it", records)
	}
	switch {
	case records == release:
		return fmt.Errorf("the records namespace %q is the release namespace: the output of tenant applies must be in a namespace of its own", records)
	case records == checks:
		return fmt.Errorf("the records namespace %q is the checks namespace, where tenant check pods run", records)
	case slices.Contains(platform, records):
		return fmt.Errorf("the records namespace %q is a platform namespace", records)
	}
	for _, p := range tenantPatterns {
		re, err := regexp.Compile(p)
		if err != nil {
			return fmt.Errorf("tenant namespace pattern %q: %w", p, err)
		}
		if re.MatchString(records) {
			return fmt.Errorf("the records namespace %q matches the tenant namespace pattern %q", records, p)
		}
	}
	return nil
}
