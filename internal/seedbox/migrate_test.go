package seedbox

import (
	"os"
	"strings"
	"testing"
)

const oldGrantYAML = `# alice's box, from before the allowlist.
namespace: alice

gateway:
  host: alice.example.com

apps:
  qbittorrent:
    enabled: true
  sonarr:
    enabled: true
    instances:
      - suffix: ""
        category: tv
        enabled: true
      - suffix: 4k
        category: tv-4k
        enabled: false
  radarr:
    enabled: false
`

// A grant from before the allowlist moves each enabled app to the values and gets
// an allow list of exactly what was on: nothing widens in the move.
func TestMigrateGrantMovesEnabledToValues(t *testing.T) {
	grant := writeTemp(t, "alice.yaml", oldGrantYAML)
	values := writeTemp(t, "values.yaml", "# her tuning\nwiring:\n  timeoutSeconds: 60\n")
	s, err := loadForTest(t, grant, values)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	moved, err := s.MigrateGrant()
	if err != nil {
		t.Fatalf("MigrateGrant: %v", err)
	}
	if !moved {
		t.Fatal("MigrateGrant moved nothing")
	}
	grantBody, _ := os.ReadFile(grant)
	valuesBody, _ := os.ReadFile(values)
	for _, gone := range []string{"enabled:", "qbittorrent:", "radarr:"} {
		if strings.Contains(string(grantBody), gone) {
			t.Errorf("the grant still holds %q:\n%s", gone, grantBody)
		}
	}
	if !strings.Contains(string(grantBody), "allow:\n  - qbittorrent\n  - sonarr") {
		t.Errorf("the grant does not allow what was on:\n%s", grantBody)
	}
	for _, want := range []string{
		"# her tuning",
		"apps:\n  qbittorrent:\n    enabled: true",
		"sonarr:\n    enabled: true\n    run:\n      - sonarr",
		"radarr:\n    enabled: false",
	} {
		if !strings.Contains(string(valuesBody), want) {
			t.Errorf("the values do not hold %q:\n%s", want, valuesBody)
		}
	}
	if strings.Contains(string(valuesBody), "sonarr-4k") {
		t.Errorf("the migration turned on an instance that was off:\n%s", valuesBody)
	}
}

// Root's own box allows every app; a second run finds nothing to move, so an
// apply after an update is not a second edit.
func TestMigrateGrantIsIdempotentAndRootAllowsAll(t *testing.T) {
	grant := writeTemp(t, "root.yaml", oldGrantYAML)
	s, err := loadForTest(t, grant, writeTemp(t, "values.yaml", ""))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := s.MigrateGrant(); err != nil {
		t.Fatalf("MigrateGrant: %v", err)
	}
	body, _ := os.ReadFile(grant)
	if !strings.Contains(string(body), "allow:\n  - all") {
		t.Errorf("root's grant does not allow all:\n%s", body)
	}
	reloaded, err := loadForTest(t, grant, s.Values.Path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	moved, err := reloaded.MigrateGrant()
	if err != nil {
		t.Fatalf("second MigrateGrant: %v", err)
	}
	if moved {
		t.Error("the second run moved something")
	}
}

// Both shapes at once is a file box refuses rather than guesses at.
func TestMigrateGrantRefusesAHalfState(t *testing.T) {
	grant := writeTemp(t, "alice.yaml", oldGrantYAML+"allow: [all]\n")
	s, err := loadForTest(t, grant, writeTemp(t, "values.yaml", ""))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, err = s.MigrateGrant()
	if err == nil || !strings.Contains(err.Error(), "has both allow: and apps.qbittorrent.enabled") {
		t.Fatalf("MigrateGrant = %v, want one plain line naming both shapes", err)
	}
}
