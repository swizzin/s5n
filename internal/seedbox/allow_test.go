package seedbox

import (
	"strings"
	"testing"
)

// allowGrant is the smallest grant a test can vary: only what Merge checks.
func allowGrant(allow string) string {
	return "namespace: alice\n" + allow + "gateway:\n  host: alice.example.com\n"
}

// A group in `allow` expands to that group's apps, `all` to every catalog app, and
// an app name to itself: the set is what the values are checked against.
func TestAllowExpandsNamesGroupsAndAll(t *testing.T) {
	cases := []struct {
		name  string
		allow string
		want  []string
	}{
		{"one app", "allow: [sonarr]\n", []string{"sonarr"}},
		{"a group", "allow: [library]\n", []string{"bazarr", "radarr", "sonarr"}},
		{"two groups", "allow: [usenet, tools]\n", []string{"sabnzbd", "syncthing"}},
		{"everything", "allow: [all]\n", []string{"bazarr", "jellyfin", "plex", "prowlarr", "qbittorrent", "radarr", "sabnzbd", "seerr", "sonarr", "syncthing", "tautulli", "transmission"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, err := loadForTest(t, writeTemp(t, "grant.yaml", allowGrant(tc.allow)), "")
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			allowed, err := s.Allowed()
			if err != nil {
				t.Fatalf("Allowed: %v", err)
			}
			for _, app := range tc.want {
				if !allowed.Has(app) {
					t.Errorf("%s is not allowed; got %v", app, allowed.Apps())
				}
			}
			if tc.name != "everything" && len(allowed.Apps()) != len(tc.want) {
				t.Errorf("allowed %d apps, want %d: %v", len(allowed.Apps()), len(tc.want), allowed.Apps())
			}
		})
	}
}

// A word that is neither an app nor a group is refused by name and line, and a
// grant with no allow is refused by the key's name: a missing key never means
// every app.
func TestAllowRefusesWhatTheCatalogDoesNotName(t *testing.T) {
	s, err := loadForTest(t, writeTemp(t, "grant.yaml", allowGrant("allow: [library, sonarr, sonarrr]\n")), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, err = s.Allowed()
	if err == nil || !strings.Contains(err.Error(), `"sonarrr" is neither an app nor a catalog group`) {
		t.Fatalf("Allowed = %v, want the unknown word named", err)
	}
	if !strings.Contains(err.Error(), "grant.yaml:2") {
		t.Fatalf("error = %v, want the file and line", err)
	}

	s, err = loadForTest(t, writeTemp(t, "grant.yaml", allowGrant("")), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, err = s.Allowed()
	if err == nil || !strings.Contains(err.Error(), "allow is missing") {
		t.Fatalf("Allowed = %v, want the missing key named", err)
	}
}

// The values turn an allowed app on. One the grant does not allow is refused
// before Helm, naming the app, the values line and the grant's allow line.
func TestMergeRefusesAnAppTheGrantDoesNotAllow(t *testing.T) {
	grant := writeTemp(t, "grant.yaml", allowGrant("allow: [library]\n"))
	values := writeTemp(t, "values.yaml", "apps:\n  sonarr:\n    enabled: true\n  plex:\n    enabled: true\n")
	s, err := loadForTest(t, grant, values)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, err = s.Merge()
	if err == nil {
		t.Fatal("Merge turned on an app the grant does not allow")
	}
	for _, want := range []string{"values.yaml:5: apps.plex.enabled", "does not allow", "grant.yaml:2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %q:\n%v", want, err)
		}
	}
}

// The grant's instance list says which instances exist; the values name which run,
// and a name the grant does not hold is refused like a disallowed app.
func TestValuesRunMustNameAGrantedInstance(t *testing.T) {
	grant := writeTemp(t, "grant.yaml", allowGrant("allow: [all]\n")+`apps:
  sonarr:
    instances:
      - suffix: ""
        category: tv
`)
	values := writeTemp(t, "values.yaml", "apps:\n  sonarr:\n    enabled: true\n    run: [sonarr, sonarr-4k]\n")
	s, err := loadForTest(t, grant, values)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, err = s.Merge()
	if err == nil || !strings.Contains(err.Error(), `"sonarr-4k" is not an instance the grant holds`) {
		t.Fatalf("Merge = %v, want the ungranted instance named", err)
	}
}

// The values name instances; Merge folds them into the grant's list as each entry's
// enabled, and the box-only key never reaches the chart.
func TestMergeFoldsRunIntoTheInstanceList(t *testing.T) {
	grant := writeTemp(t, "grant.yaml", allowGrant("allow: [all]\n")+`apps:
  sonarr:
    instances:
      - suffix: ""
        category: tv
      - suffix: 4k
        category: tv-4k
`)
	values := writeTemp(t, "values.yaml", "apps:\n  sonarr:\n    enabled: true\n    run: [sonarr-4k]\n")
	s, err := loadForTest(t, grant, values)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	merged, err := s.Merge()
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	sonarr, _ := merged["apps"].(map[string]any)["sonarr"].(map[string]any)
	if _, ok := sonarr[ValuesRunKey]; ok {
		t.Error("apps.sonarr.run reached the chart values")
	}
	instances, _ := sonarr["instances"].([]any)
	if got := instances[0].(map[string]any)["enabled"]; got != false {
		t.Errorf("instances[0].enabled = %v, want the default instance off", got)
	}
	if got := instances[1].(map[string]any)["enabled"]; got != true {
		t.Errorf("instances[1].enabled = %v, want the 4k instance on", got)
	}
}

// An app the values turn on without a `run` list runs its default instance: a hand
// edit of `enabled: true` starts the app, never zero workloads.
func TestEnabledWithoutRunRunsTheDefaultInstance(t *testing.T) {
	grant := writeTemp(t, "grant.yaml", allowGrant("allow: [all]\n")+`apps:
  sonarr:
    instances:
      - suffix: ""
        category: tv
      - suffix: 4k
        category: tv-4k
`)
	values := writeTemp(t, "values.yaml", "apps:\n  sonarr:\n    enabled: true\n")
	s, err := loadForTest(t, grant, values)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	merged, err := s.Merge()
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	sonarr, _ := merged["apps"].(map[string]any)["sonarr"].(map[string]any)
	instances, _ := sonarr["instances"].([]any)
	if got := instances[0].(map[string]any)["enabled"]; got != true {
		t.Errorf("instances[0].enabled = %v, want the default instance on", got)
	}
	if got := instances[1].(map[string]any)["enabled"]; got != false {
		t.Errorf("instances[1].enabled = %v, want the 4k instance off until named", got)
	}
}
