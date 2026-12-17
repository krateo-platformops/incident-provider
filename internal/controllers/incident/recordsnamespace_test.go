package incident

import (
	"strings"
	"testing"
)

func TestValidateRecordsNamespace(t *testing.T) {
	platform, patterns := []string{"krateo-system"}, []string{"^tenant-", "^acme(-.*)?$"}
	for _, tc := range []struct {
		records string
		want    string // substring of the error, "" for none
	}{
		{"", ""},
		{"krateo-incident-records", ""},
		{"krateo-system", "release namespace"},
		{"krateo-incident-checks", "checks namespace"},
		{"platform-x", "platform namespace"},
		{"tenant-records", "tenant namespace pattern"},
		{"acme", "tenant namespace pattern"},
		{"acme-records", "tenant namespace pattern"},
		{"acmecorp", ""},
	} {
		err := ValidateRecordsNamespace(tc.records, "krateo-system", "krateo-incident-checks", append(platform, "platform-x"), patterns)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%q: unexpected error %v", tc.records, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%q: error %v, want one containing %q", tc.records, err, tc.want)
		}
	}
	if err := ValidateRecordsNamespace("x", "r", "c", nil, []string{"("}); err == nil {
		t.Error("a bad pattern must be an error, not silently pass")
	}
}
