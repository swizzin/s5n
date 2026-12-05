package seedbox

import (
	"reflect"
	"strings"
	"testing"
)

// Two values reach the release from the grant rather than a file: login (one
// app's own account is named after it) and knownProxies (the pod network the app
// trusts a forwarded address from). Both are written only for a chart that
// declares them, because box reads releases back to its oldest upgrade-from.
func TestEffectiveCarriesTheGrantsLoginAndPodNetwork(t *testing.T) {
	s := loadFixture(t, "values.yaml")
	// The fixture grant has no login; the one this box was made for does.
	s.Grant.data["login"] = "alice"
	s.Grant.data["apps"] = map[string]any{
		"jellyfin": map[string]any{
			"enabled":      true,
			"knownProxies": []any{"10.244.1.0/24", "10.244.0.0/24"},
		},
	}
	values, err := s.Effective(realChart(t))
	if err != nil {
		t.Fatalf("Effective: %v", err)
	}
	if got := values["login"]; got != "alice" {
		t.Fatalf("login = %v, want the grant's account", got)
	}
	jellyfin, _ := values["apps"].(map[string]any)["jellyfin"].(map[string]any)
	if jellyfin == nil {
		t.Fatal("apps.jellyfin is not in the effective values")
	}
	want := []any{"10.244.1.0/24", "10.244.0.0/24"}
	if !reflect.DeepEqual(jellyfin["knownProxies"], want) {
		t.Fatalf("apps.jellyfin.knownProxies = %v, want %v", jellyfin["knownProxies"], want)
	}
}

// Both keys are root's, so a user editing their own file is refused by name.
func TestAValuesFileMayNotNameTheGrantsLoginOrPodNetwork(t *testing.T) {
	s := loadFixture(t, "values.yaml")
	for _, key := range []string{"login", "apps.jellyfin.knownProxies", "global.appArmor"} {
		err := s.SetValue(key, "x")
		if err == nil {
			t.Fatalf("%s was written into the user's file", key)
		}
		if !strings.Contains(err.Error(), "set by") {
			t.Fatalf("%s: error = %v, want it to say the key is not the file's", key, err)
		}
	}
}

// The chart may only name an AppArmor profile where kubelet accepts one, so the
// answer reaches Helm from the grant: true where the host enforces AppArmor, false
// where it does not, and absent for a release whose schema has no such key.
func TestEffectiveCarriesTheHostsAppArmorAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		grant bool
		chart func(t *testing.T) Chart
		want  any
	}{
		{name: "a host that enforces AppArmor", grant: true, chart: realChart, want: true},
		{name: "a host without AppArmor keeps the chart's false", chart: realChart, want: false},
		{name: "a release from before the key", grant: true, chart: olderChart, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Load(copyFixture(t, "grant.yaml"), fixture(t, "values.yaml"))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if tc.grant {
				if err := s.SetGrant("global.appArmor", true); err != nil {
					t.Fatalf("the grant refused the host's AppArmor answer: %v", err)
				}
			}
			values, err := s.Effective(tc.chart(t))
			if err != nil {
				t.Fatalf("Effective: %v", err)
			}
			global, _ := values["global"].(map[string]any)
			if got := global["appArmor"]; got != tc.want {
				t.Fatalf("global.appArmor = %v, want %v", got, tc.want)
			}
		})
	}
}

// olderChart is a release from before global.appArmor: its values and schema have
// no such key, and an injected one would be a key its schema refuses.
func olderChart(t *testing.T) Chart {
	t.Helper()
	return Chart{
		Values: []byte("apps: {}\nglobal:\n  puid: 1000\n  pgid: 1000\n  tz: Etc/UTC\n"),
		Schema: []byte(`{"type": "object", "properties": {
			"global": {"type": "object", "additionalProperties": false,
				"required": ["puid", "pgid", "tz"],
				"properties": {"puid": {"type": "integer"}, "pgid": {"type": "integer"}, "tz": {"type": "string"}}}
		}}`),
	}
}
