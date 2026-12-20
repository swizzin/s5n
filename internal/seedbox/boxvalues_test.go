package seedbox

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Two values reach the release from the grant rather than a file: login (one
// app's own account is named after it) and knownProxies (the pod network the app
// trusts a forwarded address from). Both are injected unconditionally on every
// apply, and a chart that does not declare them refuses in validation.
func TestEffectiveCarriesTheGrantsLoginAndPodNetwork(t *testing.T) {
	s := loadFixture(t, "values.yaml")
	// The fixture grant has no login; the one this box was made for does.
	s.Grant.data["login"] = "alice"
	s.Grant.data["apps"] = map[string]any{
		"sonarr": map[string]any{
			"instances": []any{
				map[string]any{"suffix": "", "category": "tv"},
				map[string]any{"suffix": "4k", "category": "tv-4k"},
			},
		},
		"radarr": map[string]any{
			"instances": []any{map[string]any{"suffix": "", "category": "movies"}},
		},
		"jellyfin": map[string]any{
			"enabled":      true,
			"knownProxies": []any{"10.244.1.0/24", "10.244.0.0/24"},
		},
		"nzbget": map[string]any{
			"enabled":      true,
			"authorizedIP": []any{"10.244.0.0/24"},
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
	nzbget, _ := values["apps"].(map[string]any)["nzbget"].(map[string]any)
	if nzbget == nil {
		t.Fatal("apps.nzbget is not in the effective values")
	}
	if got := nzbget["authorizedIP"]; !reflect.DeepEqual(got, []any{"10.244.0.0/24"}) {
		t.Fatalf("apps.nzbget.authorizedIP = %v, want the grant's list", got)
	}
}

// These keys are root's, so a user editing their own file is refused by name.
func TestAValuesFileMayNotNameTheGrantsLoginOrPodNetwork(t *testing.T) {
	s := loadFixture(t, "values.yaml")
	for _, key := range []string{"login", "apps.jellyfin.knownProxies", "apps.nzbget.authorizedIP", "global.appArmor"} {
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
// answer reaches Helm from the grant: true where the host enforces AppArmor and
// false where it does not.
func TestEffectiveCarriesTheHostsAppArmorAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		grant bool
		chart func(t *testing.T) Chart
		want  any
	}{
		{name: "a host that enforces AppArmor", grant: true, chart: realChart, want: true},
		{name: "a host without AppArmor keeps the chart's false", chart: realChart, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Load(copyFixture(t, "grant.yaml"), fixture(t, "values.yaml"))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			s.Groups = testGroups()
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

// An older release's schema without the current keys refuses in every host
// state, including a host that does not enforce AppArmor (answer false) and
// empty login or pod-network answers.
func TestEffectiveRefusesAnOlderChartMissingAnyCurrentKey(t *testing.T) {
	cases := []struct {
		key  string
		path []string
		// setup prepares the grant state that exercises the key, if any.
		setup func(*testing.T, *Seedbox)
	}{
		{"global.appArmor", []string{"global", "appArmor"}, func(t *testing.T, s *Seedbox) {
			if err := s.SetGrant("global.appArmor", false); err != nil {
				t.Fatalf("set appArmor false: %v", err)
			}
		}},
		{"login", []string{"login"}, func(t *testing.T, s *Seedbox) {
			s.Grant.data["login"] = ""
		}},
		{"apps.jellyfin.knownProxies", []string{"apps", "jellyfin", "knownProxies"}, nil},
		{"apps.navidrome.trustedProxies", []string{"apps", "navidrome", "trustedProxies"}, nil},
		{"apps.nzbget.authorizedIP", []string{"apps", "nzbget", "authorizedIP"}, nil},
		{"apps.qbittorrent.authBypass", []string{"apps", "qbittorrent", "authBypass"}, nil},
		{"apps.qbittorrent.preset", []string{"apps", "qbittorrent", "preset"}, nil},
		{"apps.qbittorrent.torrent.port", []string{"apps", "qbittorrent", "torrent", "port"}, func(t *testing.T, s *Seedbox) {
			if err := s.SetGrant("apps.qbittorrent.torrent.port", 30042); err != nil {
				t.Fatalf("set torrent port: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			s, err := Load(copyFixture(t, "grant.yaml"), fixture(t, "values.yaml"))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			s.Groups = testGroups()
			if tc.setup != nil {
				tc.setup(t, s)
			}
			chart := chartWithoutKey(t, tc.path)
			if _, err := s.Effective(chart); err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("Effective with %s missing = %v, want a refusal naming %s", tc.key, err, tc.key)
			}
		})
	}
	t.Run("an older chart without appArmor and the host answer false", func(t *testing.T) {
		s, err := Load(copyFixture(t, "grant.yaml"), fixture(t, "values.yaml"))
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		s.Groups = testGroups()
		if err := s.SetGrant("global.appArmor", false); err != nil {
			t.Fatalf("set appArmor false: %v", err)
		}
		if _, err := s.Effective(olderChart(t)); err == nil || !strings.Contains(err.Error(), "global.appArmor") {
			t.Fatalf("Effective = %v, want the older schema to refuse global.appArmor=false", err)
		}
	})
}

// chartWithoutKey is the real chart with one values/schema path removed, the
// shape of a pre-0.8.32 release.
func chartWithoutKey(t *testing.T, path []string) Chart {
	t.Helper()
	c := realChart(t)
	var values map[string]any
	if err := yaml.Unmarshal(c.Values, &values); err != nil {
		t.Fatalf("chart values: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(c.Schema, &schema); err != nil {
		t.Fatalf("chart schema: %v", err)
	}
	deleteKey(values, path)
	deleteSchemaKey(schema, path)
	valuesBytes, err := yaml.Marshal(values)
	if err != nil {
		t.Fatalf("encode chart values: %v", err)
	}
	schemaBytes, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("encode chart schema: %v", err)
	}
	return Chart{Values: valuesBytes, Schema: schemaBytes}
}

func deleteKey(doc map[string]any, path []string) {
	cur := doc
	for _, key := range path[:len(path)-1] {
		next, ok := cur[key].(map[string]any)
		if !ok {
			return
		}
		cur = next
	}
	delete(cur, path[len(path)-1])
}

func deleteSchemaKey(schema map[string]any, path []string) {
	cur := schema
	for i, key := range path {
		props, ok := cur["properties"].(map[string]any)
		if !ok {
			return
		}
		if i == len(path)-1 {
			delete(props, key)
			return
		}
		next, ok := props[key].(map[string]any)
		if !ok {
			return
		}
		cur = next
	}
}

// An older release's schema without the current keys is refused: box injects
// them unconditionally rather than checking the schema first.
func TestEffectiveRefusesAnOlderChartWithoutTheCurrentKeys(t *testing.T) {
	s, err := Load(copyFixture(t, "grant.yaml"), fixture(t, "values.yaml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	s.Groups = testGroups()
	if err := s.SetGrant("global.appArmor", true); err != nil {
		t.Fatalf("the grant refused the host's AppArmor answer: %v", err)
	}
	if _, err := s.Effective(olderChart(t)); err == nil || !strings.Contains(err.Error(), "global.appArmor") {
		t.Fatalf("Effective = %v, want the injected key refused by the older schema", err)
	}
}
