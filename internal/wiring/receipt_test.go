package wiring

import (
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// A copied credential is never shown as "old -> new": the receipt says only that it
// was set, or that it changed, and prints neither value (AGENTS.md invariant 7).
func TestACredentialFieldReadsSetOrChangedAndNeverItsValue(t *testing.T) {
	res := &Result{Status: "ok", Steps: []Step{{
		Name: "bazarr/sonarr", Result: "ok", Detail: "updated",
		Drift: []apps.FieldChange{
			{Field: "sonarr.apikey", Secret: true},
			{Field: "sonarr.apikey", Secret: true, Present: true},
			{Field: "sonarr.ip", Old: "10.0.0.9", New: "sonarr"},
		},
	}}}
	got := Summary(res)
	for _, want := range []string{
		"sonarr.apikey: (set)",
		"sonarr.apikey: (changed)",
		"sonarr.ip: 10.0.0.9 -> sonarr",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("summary does not contain %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "sonarr.apikey:  -> ") {
		t.Errorf("a credential is rendered as an empty change:\n%s", got)
	}
}
