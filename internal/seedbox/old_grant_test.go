package seedbox

import (
	"os"
	"strings"
	"testing"
)

const preAllowlistGrantYAML = `# alice's box, from before the allowlist.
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

// A grant written before the allowlist is read by no box that reads the current
// shape: it is refused naming the key and allow:, and neither file is rewritten.
func TestOldGrantShapeIsRefusedAndNotMigrated(t *testing.T) {
	for _, tc := range []struct {
		name   string
		grant  string
		values string
		want   []string
	}{
		{
			name:   "no allow list",
			grant:  preAllowlistGrantYAML,
			values: "# her tuning\nwiring:\n  timeoutSeconds: 60\n",
			want:   []string{"apps.qbittorrent.enabled", "allow:"},
		},
		{
			name:   "both shapes",
			grant:  preAllowlistGrantYAML + "allow: [all]\n",
			values: "# her tuning\nwiring:\n  timeoutSeconds: 60\n",
			want:   []string{"apps.qbittorrent.enabled", "allow:"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := writeTemp(t, "alice.yaml", tc.grant)
			values := writeTemp(t, "values.yaml", tc.values)
			_, err := Load(grant, values)
			if err == nil {
				t.Fatal("Load = nil, want the old pre-allowlist grant refused")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal does not name %q:\n%v", want, err)
				}
			}
			grantBody, _ := os.ReadFile(grant)
			valuesBody, _ := os.ReadFile(values)
			if string(grantBody) != tc.grant {
				t.Errorf("the old grant was rewritten:\n%s", grantBody)
			}
			if string(valuesBody) != tc.values {
				t.Errorf("the values file was rewritten:\n%s", valuesBody)
			}
		})
	}
}

// A grant without allow is refused even when it carries no old app switch.
func TestGrantWithoutAllowIsRefused(t *testing.T) {
	grant := writeTemp(t, "alice.yaml", "namespace: alice\ngateway:\n  host: alice.example.com\n")
	values := writeTemp(t, "values.yaml", "apps:\n  qbittorrent:\n    enabled: true\n")
	_, err := Load(grant, values)
	if err == nil || !strings.Contains(err.Error(), "allow is missing") {
		t.Fatalf("Load = %v, want the missing allow key named", err)
	}
}

// A grant's app, port-block or instance switch is refused even when its value is a
// mapping: an empty mapping must not skip the grant-ownership check or overlay.
func TestMappingValuedGrantSwitchesAreRefused(t *testing.T) {
	base := "namespace: alice\ngateway:\n  host: alice.example.com\nallow: [all]\n"
	cases := []struct {
		name string
		apps string
		want string
	}{
		{
			name: "app enabled mapping",
			apps: "apps:\n  qbittorrent:\n    enabled: {}\n",
			want: "apps.qbittorrent.enabled",
		},
		{
			name: "block enabled mapping",
			apps: "apps:\n  qbittorrent:\n    torrent:\n      enabled: {}\n",
			want: "apps.qbittorrent.torrent.enabled",
		},
		{
			name: "instance enabled mapping",
			apps: "apps:\n  sonarr:\n    instances:\n      - suffix: \"\"\n        category: tv\n        enabled: {}\n",
			want: "apps.sonarr.instances[0].enabled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			grant := writeTemp(t, "grant.yaml", base+tc.apps)
			values := writeTemp(t, "values.yaml", "apps:\n  qbittorrent:\n    enabled: true\n")
			_, err := Load(grant, values)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
}
