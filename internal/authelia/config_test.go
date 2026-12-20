package authelia

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/seedbox"
)

// fixtureValues is a seedbox's merged values with both flavours of instance.
func fixtureValues() map[string]any {
	app := func(extra map[string]any) map[string]any {
		out := map[string]any{"enabled": true, "port": 1}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	arr := func(hd, fourKay bool) map[string]any {
		return map[string]any{
			"enabled":   true,
			"envPrefix": "SONARR__",
			"instances": []any{
				map[string]any{"suffix": "", "enabled": hd, "category": "tv"},
				map[string]any{"suffix": "4k", "enabled": fourKay, "category": "4K/TV"},
			},
		}
	}
	return map[string]any{
		"apps": map[string]any{
			"sonarr":      arr(true, true),
			"radarr":      arr(true, false),
			"prowlarr":    app(map[string]any{"envPrefix": "PROWLARR__"}),
			"plex":        app(nil),
			"seerr":       app(nil),
			"tautulli":    app(nil),
			"qbittorrent": app(nil),
		},
	}
}

// selfLogin is the catalog's answer for this fixture: the apps that sign their users in
// themselves.
var selfLogin = []string{"plex", "seerr", "tautulli"}

func TestRulesExact(t *testing.T) {
	got := Rules("box.example.com", "alice", seedbox.Instances(fixtureValues()), nil, selfLogin, nil, nil)
	host := "box.example.com"
	want := []Rule{
		{Domain: host, Policy: "bypass", Resources: []string{`^/auth([/?].*)?$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/plex([/?].*)?$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/prowlarr/api([/?].*)?$`, `^/prowlarr/ping$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/radarr/api([/?].*)?$`, `^/radarr/ping$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/seerr([/?].*)?$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/sonarr/api([/?].*)?$`, `^/sonarr/ping$`}},
		// The 4K instance is its own prefix, so it needs its own rules.
		{Domain: host, Policy: "bypass", Resources: []string{`^/sonarr-4k/api([/?].*)?$`, `^/sonarr-4k/ping$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/tautulli([/?].*)?$`}},
		{Domain: host, Policy: "one_factor", Subject: "alice"},
	}
	if !reflect.DeepEqual(got, want) {
		var b strings.Builder
		for _, r := range got {
			b.WriteString("\n    " + r.Policy + " " + strings.Join(r.Resources, " ") + " " + r.Subject)
		}
		t.Fatalf("rules =%s\nwant %#v", b.String(), want)
	}
}

// qBittorrent's UI and API are behind the login: the Arrs reach it over the
// cluster network, not through the Gateway.
func TestRulesLeaveQBittorrentBehindTheLogin(t *testing.T) {
	for _, r := range Rules("box.example.com", "alice", seedbox.Instances(fixtureValues()), nil, selfLogin, nil, nil) {
		for _, resource := range r.Resources {
			if strings.HasPrefix(resource, `^/qbittorrent`) {
				t.Fatalf("qBittorrent is exempted from the login by %q", resource)
			}
		}
	}
}

// An app whose route is off is published nowhere, so the login has nothing to say about
// it: no path bypass, and no rule for a name nobody serves.
func TestRulesSkipUnpublishedApps(t *testing.T) {
	values := fixtureValues()
	apps := values["apps"].(map[string]any)
	apps["sonarr"].(map[string]any)["route"] = false
	apps["plex"].(map[string]any)["route"] = false
	got := Rules("box.example.com", "alice", seedbox.Instances(values),
		[]string{"plex.box.example.com"}, selfLogin, nil, nil)
	for _, r := range got {
		if r.Domain == "plex.box.example.com" {
			t.Fatalf("the login has a rule for an unpublished app's host: %#v", r)
		}
		for _, resource := range r.Resources {
			if strings.HasPrefix(resource, `^/sonarr`) {
				t.Fatalf("an unpublished app is exempted from the login by %q", resource)
			}
		}
	}
}

// A host with no apps still has a login: the portal is always there.
func TestRulesWithNoApps(t *testing.T) {
	got := Rules("box.example.com", "alice", nil, nil, nil, nil, nil)
	if len(got) != 2 {
		t.Fatalf("rules = %#v, want the portal and the login", got)
	}
	if got[1].Policy != "one_factor" || got[1].Subject != "alice" {
		t.Fatalf("last rule = %#v", got[1])
	}
	if got[1].Domain != "box.example.com" {
		t.Fatalf("login rule domain = %q, want the box's host", got[1].Domain)
	}
}

// An app served at a name of its own leaves its path behind: its rule is the whole
// <app>.<domain>, and a leftover path rule would serve a route the chart no longer
// creates.
func TestRulesFollowAnAppToItsOwnHost(t *testing.T) {
	got := Rules("box.example.com", "alice", seedbox.Instances(fixtureValues()), []string{"plex.box.example.com", "seerr.box.example.com"}, selfLogin, nil, nil)
	host := "box.example.com"
	want := []Rule{
		{Domain: host, Policy: "bypass", Resources: []string{`^/auth([/?].*)?$`}},
		// Sorted instance order: plex, prowlarr, radarr, seerr, sonarr, ...
		{Domain: "plex." + host, Policy: "bypass"},
		{Domain: host, Policy: "bypass", Resources: []string{`^/prowlarr/api([/?].*)?$`, `^/prowlarr/ping$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/radarr/api([/?].*)?$`, `^/radarr/ping$`}},
		{Domain: "seerr." + host, Policy: "bypass"},
		{Domain: host, Policy: "bypass", Resources: []string{`^/sonarr/api([/?].*)?$`, `^/sonarr/ping$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/sonarr-4k/api([/?].*)?$`, `^/sonarr-4k/ping$`}},
		{Domain: host, Policy: "bypass", Resources: []string{`^/tautulli([/?].*)?$`}},
		{Domain: host, Policy: "one_factor", Subject: "alice"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rules = %#v\nwant %#v", got, want)
	}
	for _, r := range got {
		for _, resource := range r.Resources {
			if strings.HasPrefix(resource, `^/plex`) || strings.HasPrefix(resource, `^/seerr`) {
				t.Fatalf("a hosted app still has a path rule: %#v", r)
			}
		}
	}
}

// No rule mentions the ACME challenge: it is answered on the host's port-80
// listener, which has no login, so a bypass would be dead config.
func TestRulesMentionNoACMEChallenge(t *testing.T) {
	for _, r := range Rules("box.example.com", "alice", seedbox.Instances(fixtureValues()), nil, selfLogin, nil, nil) {
		for _, resource := range r.Resources {
			if strings.Contains(resource, "acme-challenge") || strings.Contains(resource, ".well-known") {
				t.Fatalf("rule %q still exempts the ACME challenge from the login", resource)
			}
		}
	}
}

// The bypass comes from the list, not from a name in this package: qBittorrent is
// neither own sign-in app, so its bypass can only be what this test passed.
func TestRulesBypassAnAppThatSignsItsUsersIn(t *testing.T) {
	host := "box.example.com"
	pathRule := Rule{Domain: host, Policy: PolicyBypass, Resources: []string{`^/qbittorrent([/?].*)?$`}}
	if got := Rules(host, "alice", seedbox.Instances(fixtureValues()), nil, []string{"qbittorrent"}, nil, nil); !hasRule(got, pathRule) {
		t.Fatalf("rules = %#v, want a bypass for the app under its path: %#v", got, pathRule)
	}

	hostRule := Rule{Domain: "qbittorrent." + host, Policy: PolicyBypass}
	got := Rules(host, "alice", seedbox.Instances(fixtureValues()), []string{"qbittorrent.box.example.com"}, []string{"qbittorrent"}, nil, nil)
	if !hasRule(got, hostRule) {
		t.Fatalf("rules = %#v, want the whole app host to bypass: %#v", got, hostRule)
	}
}

// A name the list leaves out is behind the login: the list is the whole answer.
func TestRulesLeaveAnAppOutOfTheBypass(t *testing.T) {
	host := "box.example.com"
	got := Rules(host, "alice", seedbox.Instances(fixtureValues()), nil, []string{"plex", "seerr"}, nil, nil)
	for _, r := range got {
		for _, resource := range r.Resources {
			if strings.HasPrefix(resource, `^/tautulli`) {
				t.Fatalf("tautulli is exempted from the login by %q although the list leaves it out", resource)
			}
		}
	}
	if !hasRule(got, Rule{Domain: host, Policy: PolicyOneFactor, Subject: "alice"}) {
		t.Fatalf("rules = %#v, want the host's one-factor rule to stand in front of tautulli", got)
	}
}

// A client path is exempt on its own and nothing beside it: the login must still ask
// for a session on `/navidrome/restore`, which only starts with the same letters.
func TestRulesExemptExactlyAClientPath(t *testing.T) {
	host := "box.example.com"
	values := map[string]any{"apps": map[string]any{
		"navidrome":   map[string]any{"enabled": true, "port": 1},
		"calibre-web": map[string]any{"enabled": true, "port": 1},
	}}
	paths := map[string][]string{"navidrome": {"/rest"}, "calibre-web": {"/opds"}}
	got := Rules(host, "alice", seedbox.Instances(values), nil, nil, paths, nil)
	if !hasRule(got, Rule{Domain: host, Policy: PolicyBypass, Resources: []string{`^/navidrome/rest([/?].*)?$`}}) {
		t.Fatalf("rules = %#v, want navidrome's /rest exempt", got)
	}
	if !hasRule(got, Rule{Domain: host, Policy: PolicyBypass, Resources: []string{`^/calibre-web/opds([/?].*)?$`}}) {
		t.Fatalf("rules = %#v, want calibre-web's /opds exempt", got)
	}
	cases := map[string]map[string]bool{
		`^/navidrome/rest([/?].*)?$`: {
			"/navidrome/rest":      true,
			"/navidrome/rest/ping": true,
			"/navidrome/rest?u=x":  true,
			"/navidrome/restore":   false,
			"/navidrome/":          false,
		},
		`^/calibre-web/opds([/?].*)?$`: {
			"/calibre-web/opds":          true,
			"/calibre-web/opds/search/x": true,
			"/calibre-web/opdshelf":      false,
		},
	}
	for resource, paths := range cases {
		re := regexp.MustCompile(resource)
		for path, want := range paths {
			if re.MatchString(path) != want {
				t.Fatalf("rule %q on %s = %v, want %v", resource, path, !want, want)
			}
		}
	}
}

// firstRule is the rule Authelia picks for path on host, as its first-match order runs.
func firstRule(rules []Rule, host, path string) Rule {
	for _, r := range rules {
		if r.Domain != host {
			continue
		}
		for _, res := range r.Resources {
			if regexp.MustCompile(res).MatchString(path) {
				return r
			}
		}
	}
	return Rule{}
}

// portalRulesMatch reports whether any one-factor rule on host matches path.
func portalRulesMatch(rules []Rule, host, path string) bool {
	for _, r := range rules {
		if r.Domain != host || r.Policy != PolicyOneFactor {
			continue
		}
		for _, res := range r.Resources {
			if regexp.MustCompile(res).MatchString(path) {
				return true
			}
		}
	}
	return false
}

// A portal path carves an exception out of a client path: the portal rule comes before
// the bypass and wins the first match, while the rest of the bypass still answers
// without a session. The match is a path segment, not a string prefix.
func TestRulesPortalPathsPrecedeTheBypass(t *testing.T) {
	host := "box.example.com"
	values := map[string]any{"apps": map[string]any{
		"qui":     map[string]any{"enabled": true, "port": 1},
		"autobrr": map[string]any{"enabled": true, "port": 1},
	}}
	clientPaths := map[string][]string{"qui": {"/api", "/proxy"}, "autobrr": {"/api"}}
	portalPaths := map[string][]string{"qui": {"/api/auth"}, "autobrr": {"/api/auth"}}
	got := Rules(host, "alice", seedbox.Instances(values), nil, nil, clientPaths, portalPaths)

	authPaths := []string{
		"/qui/api/auth",
		"/qui/api/auth/",
		"/qui/api/auth/login",
		"/qui/api/auth/oidc/callback",
		"/qui/api/auth?x=1",
		"/autobrr/api/auth",
		"/autobrr/api/auth/login",
		"/autobrr/api/auth/validate",
	}
	for _, path := range authPaths {
		r := firstRule(got, host, path)
		if r.Policy != PolicyOneFactor || r.Subject != "alice" {
			t.Errorf("%s first match = %#v, want one_factor for alice", path, r)
		}
	}
	bypassPaths := []string{
		"/qui/api/instances/",
		"/qui/api/themes",
		"/autobrr/api/healthz/readiness",
		"/qui/proxy/x/api/v2/app/version",
	}
	for _, path := range append(bypassPaths, "/qui/api/authors", "/qui/api/authz") {
		r := firstRule(got, host, path)
		if r.Policy != PolicyBypass {
			t.Errorf("%s first match = %#v, want bypass", path, r)
		}
		if portalRulesMatch(got, host, path) {
			t.Errorf("portal rule matched %s, which only shares a string prefix", path)
		}
	}
}

// Without portal paths the rule list is the one the box always had: an empty map and
// nil render the same rules.
func TestRulesWithoutPortalPathsAreUnchanged(t *testing.T) {
	values := fixtureValues()
	clientPaths := map[string][]string{"navidrome": {"/rest"}}
	withNil := Rules("box.example.com", "alice", seedbox.Instances(values), nil, selfLogin, clientPaths, nil)
	withEmpty := Rules("box.example.com", "alice", seedbox.Instances(values), nil, selfLogin, clientPaths, map[string][]string{})
	if !reflect.DeepEqual(withNil, withEmpty) {
		t.Fatalf("nil portal paths = %#v\nempty portal paths = %#v", withNil, withEmpty)
	}
	// A portal path for an app that is off changes nothing either.
	offApp := map[string][]string{"ghost": {"/api/auth"}}
	withOff := Rules("box.example.com", "alice", seedbox.Instances(values), nil, selfLogin, clientPaths, offApp)
	if !reflect.DeepEqual(withNil, withOff) {
		t.Fatalf("a portal path for an app that is not there changed the rules: %#v", withOff)
	}
}

// jfa-go's invite page is public and its admin page is at the app's own root, with
// its invite list, accounts and API beside it under their own names. The login's rule
// is anchored, so none of those is reached by the exempt page's prefix.
func TestJfaGosAdminPageAndAPIAreNotExempt(t *testing.T) {
	host := "box.example.com"
	values := map[string]any{"apps": map[string]any{
		"jfa-go":   map[string]any{"enabled": true, "port": 1},
		"jellyfin": map[string]any{"enabled": true, "port": 1},
	}}
	paths := map[string][]string{"jfa-go": {"/invite", "/user/invite", "/lang/form", "/css", "/fonts"}}
	got := Rules(host, "alice", seedbox.Instances(values), nil, nil, paths, nil)
	var exempt []*regexp.Regexp
	for _, r := range got {
		if r.Domain != host || r.Policy != PolicyBypass {
			continue
		}
		for _, res := range r.Resources {
			exempt = append(exempt, regexp.MustCompile(res))
		}
	}
	for path, want := range map[string]bool{
		"/jfa-go/invite/abc123":        true,
		"/jfa-go/invite/js/form.js":    true,
		"/jfa-go/user/invite":          true,
		"/jfa-go/lang/form":            true,
		"/jfa-go/css/v0.6.0bundle.css": true,
		"/jfa-go/fonts/hanken.woff2":   true,
		// The admin page, its list of invites, the API behind it, and the admin
		// language dump.
		"/jfa-go":             false,
		"/jfa-go/":            false,
		"/jfa-go/accounts":    false,
		"/jfa-go/settings":    false,
		"/jfa-go/invites":     false,
		"/jfa-go/invites/abc": false,
		"/jfa-go/users":       false,
		"/jfa-go/config":      false,
		"/jfa-go/user":        false,
		"/jfa-go/lang/admin":  false,
		"/jfa-go/my/account":  false,
	} {
		matched := false
		for _, re := range exempt {
			if re.MatchString(path) {
				matched = true
				break
			}
		}
		if matched != want {
			t.Errorf("%s exempt = %v, want %v", path, matched, want)
		}
	}
}

// hasRule reports whether one rendered rule is in the list, field for field.
func hasRule(rules []Rule, want Rule) bool {
	for _, r := range rules {
		if r.Domain != want.Domain || r.Policy != want.Policy || r.Subject != want.Subject {
			continue
		}
		if len(r.Resources) != len(want.Resources) {
			continue
		}
		ok := true
		for i := range r.Resources {
			if r.Resources[i] != want.Resources[i] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// A second instance of an app that signs its users in has a name of its own, and its
// rule is that name: the catalog decides the posture per app, so both instances of
// Seerr bypass the login and neither is left on a path rule.
func TestRulesFollowASecondInstanceToItsOwnName(t *testing.T) {
	values := map[string]any{"apps": map[string]any{
		"seerr": map[string]any{"enabled": true, "instances": []any{
			map[string]any{"suffix": "", "enabled": true},
			map[string]any{"suffix": "jellyfin", "enabled": true},
		}},
	}}
	host := "box.example.com"
	hosted := []string{"seerr." + host, "seerr-jellyfin." + host}
	got := Rules(host, "alice", seedbox.Instances(values), hosted, []string{"seerr"}, nil, nil)
	for _, name := range hosted {
		if !hasRule(got, Rule{Domain: name, Policy: PolicyBypass}) {
			t.Fatalf("%s has no bypass rule:\n%+v", name, got)
		}
	}
	// One login rule per name that keeps the portal, not one per app.
	if !hasRule(got, Rule{Domain: host, Policy: PolicyOneFactor, Subject: "alice"}) {
		t.Fatalf("the box's own name lost its login rule:\n%+v", got)
	}
}
