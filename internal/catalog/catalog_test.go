package catalog

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/seedbox"
)

// miniManifest is a valid manifest for testdata/mini. Every hostile case is this
// text with one thing broken, so the failure names the line a contributor got
// wrong.
const miniManifest = `apps:
  alpha:
    description: the first app
    group: library
    instances: false
    default: true
    questions:
      - key: apps.alpha.greeting
        prompt: how should it greet you
        help: shown at the top of every page
        kind: string
        default: hello
      - key: apps.alpha.verbose
        prompt: log everything
        kind: bool
        default: false
  beta:
    description: the second app
    group: media
    instances: true
    default: false
    questions:
      - key: global.tz
        prompt: timezone
        kind: string
        default: Etc/UTC
`

// brokenManifest breaks several things at once, in two apps: TestProblemsComeInFileOrder
// pins the ordering of its problem list.
const brokenManifest = `apps:
  alpha:
    description: ""
    group: library
    instances: true
    default: true
    questions:
      - key: apps.alpha.greeting
        prompt: ""
        kind: string
        default: 7
      - key: apps.alpha.verbose
        prompt: log everything
        kind: bool
        default: "no"
      - key: apps.alpha.nonsense
        prompt: nothing at all
        kind: string
      - key: apps.beta.enabled
        prompt: broken kind
        kind: whisper
  beta:
    description: the second app
    group: media
    instances: false
    questions:
      - key: apps.beta.greeting
        prompt: hi
        kind: string
      - key: apps.beta.greeting
        prompt: hi again
        kind: string
      - key: gateway.host
        prompt: host
        kind: string
      - key: apps.beta.instances[0].suffix
        prompt: list entry
        kind: string
  gamma:
    description: not an app
    group: tools
    instances: false
    default: false
    questions: []
`

func mini(t *testing.T) (values, schema []byte) {
	t.Helper()
	values, err := os.ReadFile("testdata/mini/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	schema, err = os.ReadFile("testdata/mini/values.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return values, schema
}

func parseMini(t *testing.T, manifest string) (*Catalog, error) {
	t.Helper()
	values, schema := mini(t)
	return Parse("catalog.yaml", []byte(manifest), values, schema)
}

func hosted(c *Catalog) []string {
	var out []string
	for _, a := range c.apps {
		if a.Exposure == ExposureHost {
			out = append(out, a.Name)
		}
	}
	return out
}

func TestManifestKeepsOrderAndKinds(t *testing.T) {
	cat, err := parseMini(t, miniManifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := strings.Join(cat.Names(), ","); got != "alpha,beta" {
		t.Fatalf("order = %s, want the manifest's alpha,beta", got)
	}
	if got := strings.Join(cat.Defaults(), ","); got != "alpha" {
		t.Fatalf("defaults = %s, want alpha only", got)
	}
	alpha, ok := cat.App("alpha")
	if !ok {
		t.Fatal("alpha is missing")
	}
	if alpha.Description != "the first app" || alpha.Instances || len(alpha.Questions) != 2 {
		t.Fatalf("alpha = %+v", alpha)
	}
	if got := len(alpha.Stored()); got != 2 {
		t.Fatalf("alpha stored questions = %d, want 2", got)
	}
	if got := len(alpha.Transient()); got != 0 {
		t.Fatalf("alpha transient questions = %d, want 0", got)
	}
	beta, _ := cat.App("beta")
	if !beta.Instances {
		t.Fatalf("beta should take instances: %+v", beta)
	}
	if _, ok := cat.App("gamma"); ok {
		t.Fatal("a name that is not in the manifest was found")
	}
}

func TestTransientIsASeparateList(t *testing.T) {
	manifest := strings.Replace(miniManifest,
		"      - key: global.tz\n        prompt: timezone\n        kind: string\n        default: Etc/UTC",
		"      - key: global.tz\n        prompt: timezone\n        kind: transient\n        optional: true", 1)
	cat, err := parseMini(t, manifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	beta, _ := cat.App("beta")
	if len(beta.Stored()) != 0 {
		t.Fatalf("a transient question is also a stored one: %+v", beta.Questions)
	}
	tr := beta.Transient()
	if len(tr) != 1 || tr[0].Key != "global.tz" || !tr[0].Optional {
		t.Fatalf("transient = %+v", tr)
	}
}

// A manifest that says nothing about exposure serves every app under a path, and
// `host` is what box builds its list of names from.
func TestExposureDefaultsToPathAndHostIsKept(t *testing.T) {
	cat, err := parseMini(t, miniManifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, name := range cat.Names() {
		app, _ := cat.App(name)
		if app.Exposure != ExposurePath {
			t.Fatalf("apps.%s exposure = %q, want path when the manifest says nothing", name, app.Exposure)
		}
	}
	if got := hosted(cat); len(got) != 0 {
		t.Fatalf("hosted = %v, want none", got)
	}

	manifest := strings.Replace(miniManifest,
		"    description: the first app\n",
		"    description: the first app\n    exposure: host\n", 1)
	cat, err = parseMini(t, manifest)
	if err != nil {
		t.Fatalf("parse with exposure host: %v", err)
	}
	alpha, _ := cat.App("alpha")
	if alpha.Exposure != ExposureHost {
		t.Fatalf("alpha exposure = %q, want host", alpha.Exposure)
	}
	if got := strings.Join(hosted(cat), ","); got != "alpha" {
		t.Fatalf("hosted = %s, want alpha", got)
	}
}

// An unknown exposure would render the app's route under a path nobody meant.
func TestUnknownExposureIsNamed(t *testing.T) {
	manifest := strings.Replace(miniManifest,
		"    description: the first app\n",
		"    description: the first app\n    exposure: folder\n", 1)
	_, err := parseMini(t, manifest)
	if err == nil {
		t.Fatal("an unknown exposure was accepted")
	}
	if !strings.Contains(err.Error(), `apps.alpha.exposure: "folder" is not path or host`) {
		t.Fatalf("error = %v, want it to name the entry and both values", err)
	}
}

// A host of its own is one name per instance, so an app that takes instances can be
// served at names of their own: the first instance is named after the app.
func TestHostedAppWithInstancesIsAccepted(t *testing.T) {
	manifest := strings.Replace(miniManifest,
		"    instances: true\n",
		"    instances: true\n    exposure: host\n", 1)
	cat, err := parseMini(t, manifest)
	if err != nil {
		t.Fatalf("an app with instances and a host of its own was refused: %v", err)
	}
	app, ok := cat.App("beta")
	if !ok || app.Exposure != ExposureHost {
		t.Fatalf("apps.beta = %+v, want it served at a host of its own", app)
	}
	if got := strings.Join(hosted(cat), ","); got != "beta" {
		t.Fatalf("hosted apps = %q, want beta", got)
	}
}

// An entry that says nothing sits behind the box's one login, and `login: own` is
// kept: a caller never sees an empty value either way.
func TestLoginDefaultsToThePortalAndOwnIsKept(t *testing.T) {
	cat, err := parseMini(t, miniManifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	alpha, _ := cat.App("alpha")
	if alpha.Login != LoginPortal {
		t.Fatalf("apps.alpha login = %q, want the portal when the manifest says nothing", alpha.Login)
	}
	if got := cat.SelfAuthenticating(); len(got) != 0 {
		t.Fatalf("self-authenticating = %v, want none", got)
	}

	own := strings.Replace(miniManifest,
		"    description: the first app\n",
		"    description: the first app\n    login: own\n", 1)
	cat, err = parseMini(t, own)
	if err != nil {
		t.Fatalf("parse with login own: %v", err)
	}
	if alpha, _ = cat.App("alpha"); alpha.Login != LoginOwn {
		t.Fatalf("apps.alpha login = %q, want own", alpha.Login)
	}
	if beta, _ := cat.App("beta"); beta.Login != LoginPortal {
		t.Fatalf("apps.beta login = %q, want the portal", beta.Login)
	}
	if got := strings.Join(cat.SelfAuthenticating(), ","); got != "alpha" {
		t.Fatalf("self-authenticating = %s, want alpha", got)
	}

	portal := strings.Replace(miniManifest,
		"    description: the first app\n",
		"    description: the first app\n    login: portal\n", 1)
	cat, err = parseMini(t, portal)
	if err != nil {
		t.Fatalf("parse with login portal: %v", err)
	}
	if alpha, _ = cat.App("alpha"); alpha.Login != LoginPortal {
		t.Fatalf("apps.alpha login = %q, want portal", alpha.Login)
	}
}

// An unknown login decides whether a password stands in front of the app, which
// is not a typo to guess at.
func TestUnknownLoginIsNamed(t *testing.T) {
	manifest := strings.Replace(miniManifest,
		"    description: the first app\n",
		"    description: the first app\n    login: sso\n", 1)
	_, err := parseMini(t, manifest)
	if err == nil {
		t.Fatal("an unknown login was accepted")
	}
	if !strings.Contains(err.Error(), `apps.alpha.login: "sso" is not portal or own`) {
		t.Fatalf("error = %v, want it to name the entry and both values", err)
	}
}

// realChart is charts/s5n's catalog with its values and schema, read the way Load
// reads them.
func realChart(t *testing.T) (manifest, values, schema []byte) {
	t.Helper()
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("../../charts/s5n", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	return read(FileName), read("values.yaml"), read("values.schema.json")
}

// A release published before `login:` carries none, and its apps are behind the
// portal like every other: an absent key means the box's login.
func TestLoginAbsentMeansThePortal(t *testing.T) {
	manifest, values, schema := realChart(t)
	// A release that predates the key carries neither spelling.
	old := []byte(strings.NewReplacer("    login: own\n", "", "    login: portal\n", "").Replace(string(manifest)))
	if string(old) == string(manifest) {
		t.Fatal("the chart's catalog carries no `login:` key to strip, so this fixture no longer looks like an older release")
	}
	cat, err := Parse("catalog.yaml", old, values, schema)
	if err != nil {
		t.Fatalf("parse an older chart's manifest: %v", err)
	}
	if got := strings.Join(cat.SelfAuthenticating(), ","); got != "" {
		t.Fatalf("self-authenticating = %q, want none", got)
	}
	plex, _ := cat.App("plex")
	if plex.Login != LoginPortal {
		t.Fatalf("apps.plex login = %q with no key, want the portal", plex.Login)
	}
}

// Tautulli is behind the portal: a chart that kept it off the box's login would
// serve it on a name of its own.
func TestTheChartsTautulliIsBehindThePortal(t *testing.T) {
	manifest, values, schema := realChart(t)
	cat, err := Parse("catalog.yaml", manifest, values, schema)
	if err != nil {
		t.Fatalf("parse the chart's catalog: %v", err)
	}
	tautulli, ok := cat.App("tautulli")
	if !ok {
		t.Fatal("the chart's catalog has no tautulli")
	}
	if tautulli.Login != LoginPortal {
		t.Fatalf("apps.tautulli login = %q, want the box's portal", tautulli.Login)
	}
	if strings.Contains(strings.Join(cat.SelfAuthenticating(), ","), "tautulli") {
		t.Fatalf("tautulli is still self-authenticating: %v", cat.SelfAuthenticating())
	}
}

// trustsLoginHeader are the apps whose chart signs a person in by the Remote-User header
// the box's login forwards. Envoy writes that header over a client's only when the login
// answers for the request, so such an app must never be exempt from the login: on a path
// the login lets through, a client's own Remote-User would reach the app unchanged.
//
// The one exemption it may have is a client path: a phone or reader client there carries
// its own credential, and the chart removes every forwarding header on that route
// (hack/validate-chart.sh asserts the render), so nothing a client sends is believed.
var trustsLoginHeader = []string{"calibre-web", "navidrome"}

func TestAnAppThatTrustsTheLoginHeaderIsNeverExempt(t *testing.T) {
	manifest, values, schema := realChart(t)
	cat, err := Parse("catalog.yaml", manifest, values, schema)
	if err != nil {
		t.Fatalf("parse the chart's catalog: %v", err)
	}
	self := "," + strings.Join(cat.SelfAuthenticating(), ",") + ","
	for _, name := range trustsLoginHeader {
		app, ok := cat.App(name)
		if !ok {
			t.Fatalf("the chart's catalog has no %s", name)
		}
		if app.Login != LoginPortal {
			t.Errorf("apps.%s login = %q: it trusts Remote-User, so it must stay behind the portal", name, app.Login)
		}
		if strings.Contains(self, ","+name+",") {
			t.Errorf("%s is self-authenticating, so the login would exempt it: %v", name, cat.SelfAuthenticating())
		}
		// A client path is the only exemption left, and it is one the chart strips the
		// login's headers on. Its validation is what keeps it from being wider.
		for _, p := range app.ClientPaths {
			if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "*?[]") {
				t.Errorf("apps.%s clientPaths holds %q, which is not one literal path under the app", name, p)
			}
		}
	}
}

// jfa-go's invite page is the one public page on a box: the person it invites has no
// box login. What is exempt is exactly the invite flow -- the page, the sign-up call,
// the language list and the static bundle every page loads -- and its admin page and
// API stay behind the portal. The rule the login derives from this list anchors each
// path, so a shorter entry (or this app's `/invite` matching `/invites`) would be the
// whole admin page exposed.
func TestJfaGoExemptsOnlyTheInviteFlow(t *testing.T) {
	manifest, values, schema := realChart(t)
	cat, err := Parse("catalog.yaml", manifest, values, schema)
	if err != nil {
		t.Fatalf("parse the chart's catalog: %v", err)
	}
	app, ok := cat.App("jfa-go")
	if !ok {
		t.Fatal("the chart's catalog has no jfa-go")
	}
	if app.Login != LoginPortal {
		t.Errorf("apps.jfa-go login = %q, want the portal: its admin page is behind the box's login", app.Login)
	}
	if got, want := strings.Join(app.ClientPaths, ","), "/invite,/user/invite,/lang/form,/css,/fonts"; got != want {
		t.Fatalf("apps.jfa-go clientPaths = [%s], want [%s]", got, want)
	}
	// Its admin page is served at the app's own root, so every route jfa-go registers
	// outside the invite flow has to fall through to the portal (router.go at v0.6.0).
	admin := []string{"", "/accounts", "/settings", "/activity", "/invites", "/invites/CODE", "/user", "/users", "/users/1", "/config", "/profiles", "/logs", "/backups", "/restart", "/token/login", "/lang/admin", "/my/account"}
	for _, path := range admin {
		for _, exempt := range app.ClientPaths {
			// The login's rule: the prefix, then its children and query.
			if path == exempt || strings.HasPrefix(path, exempt+"/") || strings.HasPrefix(path, exempt+"?") {
				t.Errorf("apps.jfa-go clientPaths exempts %q, and its admin page or API answers on %q", exempt, path)
			}
		}
	}
	if got := strings.Join(app.Calls, ","); got != "jellyfin" {
		t.Errorf("apps.jfa-go calls = [%s], want [jellyfin]: that is the NetworkPolicy edge it dials through", got)
	}
	if len(app.Requires) != 1 || strings.Join(app.Requires[0], ",") != "jellyfin" {
		t.Errorf("apps.jfa-go requires = %v, want [jellyfin]: it creates accounts on a Jellyfin", app.Requires)
	}
}

// The chart's client-path route must remove every header the login forwards. It is a
// template, so this reads the two files and pins the shared list rather than rendering:
// hack/validate-chart.sh proves the rendered rule carries it.
func TestTheRouteStripsEveryHeaderTheLoginForwards(t *testing.T) {
	helpers, err := os.ReadFile(filepath.Join("..", "..", "charts", "s5n", "templates", "_helpers.tpl"))
	if err != nil {
		t.Fatal(err)
	}
	workloads, err := os.ReadFile(filepath.Join("..", "..", "charts", "s5n", "templates", "workloads.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range []string{"remote-user", "remote-groups", "remote-email", "remote-name"} {
		if !strings.Contains(string(helpers), "\n- "+header+"\n") {
			t.Errorf("s5n.loginForwardedHeaders does not name %q", header)
		}
	}
	block := clientPathBlock(t, string(workloads))
	for _, want := range []string{"RequestHeaderModifier", "s5n.loginForwardedHeaders"} {
		if !strings.Contains(block, want) {
			t.Errorf("the client-path rule has no %s", want)
		}
	}
}

// clientPathBlock is the template's client-path rule: from the range over the catalog's
// paths to its end, so a filter outside the rule cannot satisfy the test.
func clientPathBlock(t *testing.T, template string) string {
	t.Helper()
	start := strings.Index(template, `include "s5n.clientPaths"`)
	if start < 0 {
		t.Fatal("workloads.yaml has no rule over catalog.yaml's clientPaths")
	}
	end := strings.Index(template[start:], "backendRefs:")
	if end < 0 {
		t.Fatal("the client-path rule has no backend")
	}
	return template[start : start+end]
}

// A client path is read from the manifest, so the login and the chart derive the same
// exemption from one field.
func TestClientPathsAreReadAndChecked(t *testing.T) {
	manifest := strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]", 1)
	cat, err := parseMini(t, manifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	alpha, _ := cat.App("alpha")
	if strings.Join(alpha.ClientPaths, ",") != "/rest" {
		t.Fatalf("apps.alpha clientPaths = %v, want [/rest]", alpha.ClientPaths)
	}
	if got := cat.ClientPaths()["alpha"]; len(got) != 1 || got[0] != "/rest" {
		t.Fatalf("Catalog.ClientPaths() = %v", cat.ClientPaths())
	}
}

// A portal path is read and validated beside the client paths, and only a path
// strictly under a client path can carve an exception out of it.
func TestPortalPathsAreReadAndChecked(t *testing.T) {
	manifest := strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [/rest/auth]", 1)
	cat, err := parseMini(t, manifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	alpha, _ := cat.App("alpha")
	if strings.Join(alpha.PortalPaths, ",") != "/rest/auth" {
		t.Fatalf("apps.alpha portalPaths = %v, want [/rest/auth]", alpha.PortalPaths)
	}
	if got := cat.PortalPaths()["alpha"]; len(got) != 1 || got[0] != "/rest/auth" {
		t.Fatalf("Catalog.PortalPaths() = %v", cat.PortalPaths())
	}
}

// The chart's API-key apps: qui keeps /api/auth behind the login while the rest of
// /api and its client proxy bypass it; autobrr does the same for its /api.
func TestTheChartsAPIKeyPaths(t *testing.T) {
	manifest, values, schema := realChart(t)
	cat, err := Parse("catalog.yaml", manifest, values, schema)
	if err != nil {
		t.Fatalf("parse the chart's catalog: %v", err)
	}
	for app, want := range map[string]struct{ client, portal string }{
		"qui":     {"/api,/proxy", "/api/auth"},
		"autobrr": {"/api", "/api/auth"},
	} {
		got, ok := cat.App(app)
		if !ok {
			t.Fatalf("the chart's catalog has no %s", app)
		}
		if strings.Join(got.ClientPaths, ",") != want.client {
			t.Errorf("apps.%s clientPaths = %v, want %s", app, got.ClientPaths, want.client)
		}
		if strings.Join(got.PortalPaths, ",") != want.portal {
			t.Errorf("apps.%s portalPaths = %v, want %s", app, got.PortalPaths, want.portal)
		}
		if got.Login != LoginPortal {
			t.Errorf("apps.%s login = %q, want the portal", app, got.Login)
		}
	}
}

// The chart's two clients, at their pinned versions: Navidrome's Subsonic API under
// /rest and Calibre-Web's OPDS feed under /opds.
func TestTheChartsClientAPIPaths(t *testing.T) {
	manifest, values, schema := realChart(t)
	cat, err := Parse("catalog.yaml", manifest, values, schema)
	if err != nil {
		t.Fatalf("parse the chart's catalog: %v", err)
	}
	for app, want := range map[string]string{"navidrome": "/rest", "calibre-web": "/opds"} {
		got, ok := cat.App(app)
		if !ok {
			t.Fatalf("the chart's catalog has no %s", app)
		}
		if len(got.ClientPaths) != 1 || got.ClientPaths[0] != want {
			t.Errorf("apps.%s clientPaths = %v, want [%s]", app, got.ClientPaths, want)
		}
		if got.Login != LoginPortal {
			t.Errorf("apps.%s login = %q, want the portal", app, got.Login)
		}
	}
}

func TestEveryPortalAppIsOpenOrClosed(t *testing.T) {
	manifest, values, schema := realChart(t)
	cat, err := Parse("catalog.yaml", manifest, values, schema)
	if err != nil {
		t.Fatalf("parse the chart's catalog: %v", err)
	}
	open := map[string]string{
		"sonarr": "", "radarr": "", "lidarr": "", "prowlarr": "",
		"tautulli":  "/api",
		"bazarr":    "/api",
		"sabnzbd":   "/api",
		"jackett":   "/api,/dl",
		"nzbhydra2": "/api,/torznab/api,/getnzb/api,/gettorrent/api,/externalapi",
		"syncthing": "/rest",
	}
	closed := map[string]string{
		"nzbget":       "its password is empty",
		"flood":        "auth=none",
		"netronome":    "its own login is off",
		"pbh":          "requireLogin=false",
		"maintainerr":  "its API checks no key",
		"deluge":       "it skips its login for the Gateway",
		"qbittorrent":  "it skips its login for the Gateway",
		"transmission": "it has no API key",
		"rtorrent":     "it has no API key",
		"filebrowser":  "noauth without auth.oidc.gatewayIP",
	}
	elsewhere := map[string]bool{"qui": true, "autobrr": true, "navidrome": true, "calibre-web": true, "jfa-go": true}
	for _, app := range cat.Apps() {
		if app.Login != LoginPortal {
			continue
		}
		got := strings.Join(app.ClientPaths, ",")
		want, isOpen := open[app.Name]
		why, isClosed := closed[app.Name]
		switch {
		case isOpen && got != want:
			t.Errorf("apps.%s clientPaths = %q, want %q", app.Name, got, want)
		case isClosed && got != "":
			t.Errorf("apps.%s clientPaths = %q, want none: %s", app.Name, got, why)
		case app.Name == "syncthing" && strings.Join(app.PortalPaths, ",") != "/rest/debug":
			t.Errorf("apps.syncthing portalPaths = %v, want /rest/debug: it checks no key", app.PortalPaths)
		case !isOpen && !isClosed && !elsewhere[app.Name]:
			t.Errorf("apps.%s is on neither list: does it check an API key on every request?", app.Name)
		}
	}
}

// Every refusal names the entry that is wrong: a manifest is untrusted input to a
// root process, and "the catalog is broken" would leave the contributor guessing.
func TestHostileManifestIsNamed(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		wants    []string
	}{
		{
			name:     "grant key",
			manifest: strings.Replace(miniManifest, "key: global.tz", "key: gateway.host", 1),
			wants:    []string{"apps.beta.questions[0].key", "gateway.host", "grant"},
		},
		{
			name:     "box-only grant key",
			manifest: strings.Replace(miniManifest, "key: global.tz", "key: namespace", 1),
			wants:    []string{"namespace", "grant"},
		},
		{
			name:     "box-sets grant key",
			manifest: strings.Replace(miniManifest, "key: global.tz", "key: storage.data.existingClaim", 1),
			wants:    []string{"storage.data.existingClaim", "set by box"},
		},
		{
			name:     "box-sets auth.edge",
			manifest: strings.Replace(miniManifest, "key: global.tz", "key: auth.edge", 1),
			wants:    []string{"auth.edge", "set by box"},
		},
		{
			name:     "unknown kind",
			manifest: strings.Replace(miniManifest, "kind: bool", "kind: integer", 1),
			wants:    []string{"apps.alpha.questions[1].kind", "integer"},
		},
		{
			name:     "missing kind",
			manifest: strings.Replace(miniManifest, "        kind: bool\n", "", 1),
			wants:    []string{"questions[1].kind", "missing"},
		},
		{
			name:     "unknown field",
			manifest: strings.Replace(miniManifest, "kind: bool", "kind: bool\n        prmopt: log everything", 1),
			wants:    []string{"prmopt"},
		},
		{
			name:     "unknown top-level field",
			manifest: "version: 2\n" + miniManifest,
			wants:    []string{"version"},
		},
		{
			name:     "key not in the schema",
			manifest: strings.Replace(miniManifest, "key: apps.alpha.greeting", "key: apps.alpha.nonsense", 1),
			wants:    []string{"apps.alpha.nonsense", "not a key in values.schema.json"},
		},
		{
			name:     "schema type mismatch",
			manifest: strings.Replace(miniManifest, "      - key: apps.alpha.verbose\n        prompt: log everything\n        kind: bool\n        default: false", "      - key: apps.alpha.verbose\n        prompt: log everything\n        kind: string\n        default: hi", 1),
			wants:    []string{"apps.alpha.questions[1].key", "is a boolean", "string question"},
		},
		{
			name:     "default type",
			manifest: strings.Replace(miniManifest, "default: false", `default: "no"`, 1),
			wants:    []string{"apps.alpha.questions[1].default", "true or false"},
		},
		{
			name:     "duplicate key",
			manifest: strings.Replace(miniManifest, "key: apps.alpha.verbose", "key: apps.alpha.greeting", 1),
			wants:    []string{"apps.alpha.questions[1].key", "asked twice"},
		},
		{
			name:     "app values.yaml does not have",
			manifest: miniManifest + "  gamma:\n    description: not an app\n    instances: false\n    default: false\n    questions: []\n",
			wants:    []string{"apps.gamma", "values.yaml has no such app"},
		},
		{
			name:     "app without an entry",
			manifest: miniManifest[:strings.Index(miniManifest, "  beta:")],
			wants:    []string{"apps.beta", "values.yaml has this app"},
		},
		{
			name:     "instances disagree with values.yaml",
			manifest: strings.Replace(miniManifest, "instances: true", "instances: false", 1),
			wants:    []string{"apps.beta.instances"},
		},
		{
			name:     "no description",
			manifest: strings.Replace(miniManifest, "description: the first app", `description: ""`, 1),
			wants:    []string{"apps.alpha.description", "is empty"},
		},
		{
			name:     "list entry key",
			manifest: strings.Replace(miniManifest, "key: global.tz", "key: apps.beta.instances[0].suffix", 1),
			wants:    []string{"apps.beta.questions[0].key"},
		},
		{
			name:     "empty prompt",
			manifest: strings.Replace(miniManifest, "prompt: timezone", `prompt: ""`, 1),
			wants:    []string{"apps.beta.questions[0].prompt", "is empty"},
		},
		{
			name:     "second document",
			manifest: miniManifest + "---\napps: {}\n",
			wants:    []string{"more than one YAML document"},
		},
		{
			name:     "empty manifest",
			manifest: "",
			wants:    []string{"is empty"},
		},
		{
			name:     "no apps key",
			manifest: "apps: {}\n",
			wants:    []string{"names no apps"},
		},
		{
			name:     "client path without a slash",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [rest]", 1),
			wants:    []string{"apps.alpha.clientPaths[0]", "does not start with /"},
		},
		{
			name:     "client path is the whole app",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/]", 1),
			wants:    []string{"apps.alpha.clientPaths[0]", "the whole app"},
		},
		{
			name:     "client path trails a slash",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest/]", 1),
			wants:    []string{"apps.alpha.clientPaths[0]", "ends with /"},
		},
		{
			name:     "client path holds a wildcard",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/re*st]", 1),
			wants:    []string{"apps.alpha.clientPaths[0]", "no business having"},
		},
		{
			name:     "client path walks up",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest/../api]", 1),
			wants:    []string{"apps.alpha.clientPaths[0]", "no business having"},
		},
		{
			name:     "client path twice",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest, /rest]", 1),
			wants:    []string{"apps.alpha.clientPaths[1]", "listed twice"},
		},
		{
			name:     "client path on an app with its own sign-in",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    login: own\n    clientPaths: [/rest]", 1),
			wants:    []string{"apps.alpha.clientPaths[0]", "signs its users in itself"},
		},
		{
			name:     "client path on an app at a host of its own",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    exposure: host\n    clientPaths: [/rest]", 1),
			wants:    []string{"apps.alpha.clientPaths[0]", "host of its own"},
		},
		{
			name:     "portal path without a slash",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [rest/auth]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "does not start with /"},
		},
		{
			name:     "portal path is the whole app",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [/]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "the whole app"},
		},
		{
			name:     "portal path trails a slash",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [/rest/auth/]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "ends with /"},
		},
		{
			name:     "portal path holds a wildcard",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [/rest/a*]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "no business having"},
		},
		{
			name:     "portal path walks up",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [/rest/../api]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "no business having"},
		},
		{
			name:     "portal path twice",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [/rest/auth, /rest/auth]", 1),
			wants:    []string{"apps.alpha.portalPaths[1]", "listed twice"},
		},
		{
			name:     "portal path above no client path",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    portalPaths: [/api/auth]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "not under", "clientPaths"},
		},
		{
			name:     "portal path outside every client path",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [/api/auth]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "not under", "clientPaths"},
		},
		{
			name:     "portal path equal to a client path",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest]\n    portalPaths: [/rest]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "not under", "clientPaths"},
		},
		{
			name:     "portal path equal to a later client path",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    clientPaths: [/rest, /rest/auth]\n    portalPaths: [/rest/auth]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "not under", "clientPaths"},
		},
		{
			name:     "portal path on an app with its own sign-in",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    login: own\n    clientPaths: [/rest]\n    portalPaths: [/rest/auth]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "signs its users in itself"},
		},
		{
			name:     "portal path on a host-exposed app",
			manifest: strings.Replace(miniManifest, "default: true", "default: true\n    exposure: host\n    clientPaths: [/rest]\n    portalPaths: [/rest/auth]", 1),
			wants:    []string{"apps.alpha.portalPaths[0]", "host of its own"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseMini(t, tc.manifest)
			if err == nil {
				t.Fatalf("the manifest was accepted:\n%s", tc.manifest)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error does not name %q: %v", want, err)
				}
			}
		})
	}
}

// Pins the whole problem list for one manifest: apps in order, then description,
// instances and questions, and within a question the prompt, default, kind and
// key. The table above cannot see a refactor that reorders the checks.
//
// The two grant problems are compared by their opening words only: the tail is
// internal/seedbox's reason, which its own tests pin.
func TestProblemsComeInFileOrder(t *testing.T) {
	values, schema := mini(t)
	_, err := Parse("catalog.yaml", []byte(brokenManifest), values, schema)
	if err == nil {
		t.Fatal("the manifest was accepted")
	}
	var listed *Error
	if !errors.As(err, &listed) {
		t.Fatalf("error = %T (%v), want a *catalog.Error", err, err)
	}
	if listed.Path != "catalog.yaml" {
		t.Fatalf("path = %q, want catalog.yaml", listed.Path)
	}
	want := []string{
		"apps.gamma: values.yaml has no such app; every entry here must name one",
		"apps.alpha.description: is empty; configure shows it when it asks which apps the box has",
		"apps.alpha.instances: says the app takes instances, but values.yaml gives it no `instances` list",
		"apps.alpha.questions[0].prompt: is empty",
		"apps.alpha.questions[0].default: a string question takes text, not a number",
		"apps.alpha.questions[1].default: a bool question takes true or false, not text",
		"apps.alpha.questions[2].key: apps.alpha.nonsense is not a key in values.schema.json",
		`apps.alpha.questions[3].kind: "whisper" is not a kind box knows (string, secret, bool, transient)`,
		"apps.beta.instances: values.yaml gives the app an `instances` list, so this must be true",
		"apps.beta.questions[0].key: apps.beta.greeting is not a key in values.schema.json",
		"apps.beta.questions[1].key: apps.beta.greeting is asked twice (also questions[0])",
		"apps.beta.questions[2].key: gateway.host is set by the grant (",
		"apps.beta.questions[3].key: apps.beta.instances[0].suffix names a list entry; a question answers one key",
		"apps.beta.questions[3].key: apps.beta.instances[0].suffix is set by the grant (",
	}
	if len(listed.Problems) != len(want) {
		t.Fatalf("problems = %d, want %d:\n%s", len(listed.Problems), len(want), strings.Join(listed.Problems, "\n"))
	}
	for i, prefix := range want {
		if !strings.HasPrefix(listed.Problems[i], prefix) {
			t.Fatalf("problems[%d] = %q, want it to start with %q\nall:\n%s",
				i, listed.Problems[i], prefix, strings.Join(listed.Problems, "\n"))
		}
	}
}

// The one test that reads the shipped chart: its manifest and values must agree,
// and a new app under `apps:` with no entry fails here rather than in init.
func TestRealChartManifestLoads(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	if len(cat.Apps()) == 0 {
		t.Fatal("the chart's catalog is empty")
	}
	for _, app := range cat.Apps() {
		if app.Description == "" {
			t.Fatalf("apps.%s has no description", app.Name)
		}
	}
	// qBittorrent asks nothing: its WebUI skips the login for the release's
	// addresses and the edge's login is the one a person uses. The values key
	// stays (the init container still seals a username).
	qbit, ok := cat.App("qbittorrent")
	if !ok {
		t.Fatal("qbittorrent is not in the catalog")
	}
	if got := len(qbit.Stored()) + len(qbit.Transient()); got != 0 {
		t.Fatalf("qbittorrent asks %d questions, want none", got)
	}
	plex, ok := cat.App("plex")
	if !ok {
		t.Fatal("plex is not in the catalog")
	}
	tr := plex.Transient()
	if len(tr) != 1 {
		t.Fatalf("plex transient questions = %d, want the claim token", len(tr))
	}
	if tr[0].Key != "secrets.plexClaimToken" || !tr[0].Optional {
		t.Fatalf("plex transient question = %+v, want secrets.plexClaimToken, optional", tr[0])
	}
	// An absolute /api path or assets built from the site root cannot live under a
	// prefix, so the chart serves them at a host of their own.
	if got := strings.Join(hosted(cat), ","); got != "plex,seerr,jellyfin,emby,pbh" {
		t.Fatalf("hosted apps = %s, want plex,seerr,jellyfin,emby,pbh", got)
	}
	for _, name := range []string{"plex", "seerr", "jellyfin", "emby", "pbh"} {
		app, _ := cat.App(name)
		if app.Exposure != ExposureHost {
			t.Fatalf("apps.%s exposure = %q, want host", name, app.Exposure)
		}
	}
	// A transient question is the exception: the kind is meant to be rare.
	for _, app := range cat.Apps() {
		if len(app.Transient()) > 1 {
			t.Fatalf("apps.%s has %d transient questions; the kind is meant to be rare", app.Name, len(app.Transient()))
		}
	}
	// The clients box registers for a box with these installed, in manifest order:
	// a box that already exists registers one when its next run takes a chart with
	// the app enabled, because the login half of every root apply writes a client
	// it does not find.
	if got := strings.Join(cat.OIDCApps([]string{"qui", "autobrr", "filebrowser", "maintainerr", "sonarr"}), ","); got != "qui,autobrr,filebrowser" {
		t.Fatalf("OIDC apps = %s, want qui,autobrr,filebrowser (only the catalog's flag makes a client)", got)
	}
	for _, name := range []string{"qui", "autobrr", "filebrowser"} {
		app, _ := cat.App(name)
		if !app.OIDC {
			t.Fatalf("apps.%s is not an OIDC client", name)
		}
	}
	if app, _ := cat.App("maintainerr"); app.OIDC {
		t.Fatal("apps.maintainerr is marked as an OIDC client")
	}

	// The opt-in apps: off unless the operator says so, no instances, nothing
	// asked. `default: false` is the assertion that matters most.
	for _, name := range []string{"qui", "autobrr", "filebrowser", "maintainerr"} {
		app, ok := cat.App(name)
		if !ok {
			t.Fatalf("%s is not in the catalog", name)
		}
		if app.Default || app.Instances {
			t.Fatalf("apps.%s = %+v, want an opt-in app with no instances", name, app)
		}
		if len(app.Questions) != 0 {
			t.Fatalf("apps.%s asks %d questions, want none", name, len(app.Questions))
		}
	}
}

// The grant's allowlist names apps and catalog groups in one list, so every entry
// names a group, a group is never an app's own name and never `all`.
func TestEveryAppNamesAGroup(t *testing.T) {
	cases := []struct {
		name, manifest string
		wants          []string
	}{
		{
			name:     "no group",
			manifest: strings.Replace(miniManifest, "    group: library\n", "", 1),
			wants:    []string{"apps.alpha.group: is missing"},
		},
		{
			name:     "a group named like an app",
			manifest: strings.Replace(miniManifest, "    group: library\n", "    group: beta\n", 1),
			wants:    []string{"apps.alpha.group", `"beta" is an app's name`},
		},
		{
			name:     "all is the grant's word",
			manifest: strings.Replace(miniManifest, "    group: library\n", "    group: all\n", 1),
			wants:    []string{"apps.alpha.group", "the grant's word for every app"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseMini(t, tc.manifest)
			if err == nil {
				t.Fatalf("the manifest was accepted:\n%s", tc.manifest)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error does not name %q: %v", want, err)
				}
			}
		})
	}
}

// The chart's own groups, from the table in docs/box.md: one group per app, named
// for the job, and `box allow <group>` is what a new app in a group inherits.
func TestTheChartsGroups(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	want := map[string][]string{
		"torrent":  {"autobrr", "deluge", "flood", "pbh", "qbittorrent", "qui", "rtorrent", "transmission"},
		"usenet":   {"nzbget", "sabnzbd"},
		"indexers": {"jackett", "nzbhydra2", "prowlarr"},
		"library":  {"bazarr", "lidarr", "radarr", "sonarr"},
		"media":    {"calibre-web", "emby", "jellyfin", "jfa-go", "maintainerr", "navidrome", "plex", "seerr", "tautulli"},
		"tools":    {"filebrowser", "netronome", "syncthing"},
	}
	got := map[string][]string{}
	for _, app := range cat.Apps() {
		if app.Group == "" {
			t.Fatalf("apps.%s names no group", app.Name)
		}
		got[app.Group] = append(got[app.Group], app.Name)
	}
	for _, apps := range got {
		sort.Strings(apps)
	}
	for group, apps := range want {
		if strings.Join(got[group], ",") != strings.Join(apps, ",") {
			t.Fatalf("group %s = %v, want %v", group, got[group], apps)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("the catalog has %d groups, want %d: %v", len(got), len(want), got)
	}
}

// A blessed repository is one app's: the admission policy narrows a grant by
// repository, so a repository two apps shared could not say which app a namespace
// may run. Two variants of one app may share it; box's own images name no app.
func TestABlessedRepositoryBelongsToOneApp(t *testing.T) {
	cat, err := parseMini(t, miniManifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	shared := `alpha:
  default:
    repository: ghcr.io/example/shared
    tag: "1.0.0"
    digest: sha256:0000000000000000000000000000000000000000000000000000000000000001
  alternate:
    repository: ghcr.io/example/shared
    tag: "1.0.0-alt"
    digest: sha256:0000000000000000000000000000000000000000000000000000000000000002
toolbox:
  default:
    repository: ghcr.io/example/shared
    tag: "1.0.0"
    digest: sha256:0000000000000000000000000000000000000000000000000000000000000003
beta:
  default:
    repository: ghcr.io/example/beta
    tag: "1.0.0"
    digest: sha256:0000000000000000000000000000000000000000000000000000000000000004
`
	if err := cat.CheckRepositories([]byte(shared)); err != nil {
		t.Fatalf("two variants of alpha and a section naming no app were refused: %v", err)
	}

	two := strings.Replace(shared, "ghcr.io/example/beta", "ghcr.io/example/shared", 1)
	if err := cat.CheckRepositories([]byte(two)); err == nil {
		t.Fatal("alpha and beta were accepted on one repository")
	} else {
		for _, want := range []string{"ghcr.io/example/shared", "alpha", "beta"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error does not name %q: %v", want, err)
			}
		}
	}
}

// The manifest says which node ports an app exposes, in the order box decides them:
// configure prints one row per port and picks each one after the last.
func TestNodePortsComeInCatalogOrder(t *testing.T) {
	manifest := strings.Replace(miniManifest,
		"    description: the first app\n",
		"    description: the first app\n    ports:\n      - block: torrent\n        row: torrent port\n", 1)
	manifest = strings.Replace(manifest,
		"    description: the second app\n",
		"    description: the second app\n    ports:\n      - block: torrent\n        row: sync port\n", 1)
	cat, err := parseMini(t, manifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []NodePort{
		{App: "alpha", Block: "torrent", Key: "apps.alpha.torrent.port", Row: "torrent port"},
		{App: "beta", Block: "torrent", Key: "apps.beta.torrent.port", Row: "sync port"},
	}
	got := cat.NodePorts()
	if len(got) != len(want) {
		t.Fatalf("node ports = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("node ports[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	alpha, _ := cat.App("alpha")
	if len(alpha.Ports) != 1 || alpha.Ports[0] != (Port{Block: "torrent", Row: "torrent port"}) {
		t.Fatalf("apps.alpha ports = %+v", alpha.Ports)
	}
}

// A port entry is untrusted input to root: each way of getting it wrong is named
// with the entry a contributor edits.
func TestPortEntryProblemsAreNamed(t *testing.T) {
	port := func(body string) string {
		return strings.Replace(miniManifest, "    description: the first app\n",
			"    description: the first app\n    ports:\n"+body, 1)
	}
	both := strings.Replace(miniManifest, "    description: the first app\n",
		"    description: the first app\n    ports:\n      - block: torrent\n        row: torrent port\n", 1)
	both = strings.Replace(both, "    description: the second app\n",
		"    description: the second app\n    ports:\n      - block: torrent\n        row: torrent port\n", 1)
	cases := []struct {
		name     string
		manifest string
		wants    []string
	}{
		{
			name:     "an empty block",
			manifest: port("      - block: \"\"\n        row: torrent port\n"),
			wants:    []string{"apps.alpha.ports[0].block", "is empty"},
		},
		{
			name:     "a block that is a path",
			manifest: port("      - block: torrent.port\n        row: torrent port\n"),
			wants:    []string{"apps.alpha.ports[0].block", "not one key"},
		},
		{
			name:     "an empty row",
			manifest: port("      - block: torrent\n        row: \"\"\n"),
			wants:    []string{"apps.alpha.ports[0].row", "is empty"},
		},
		{
			name:     "a block the schema does not describe",
			manifest: port("      - block: peer\n        row: torrent port\n"),
			wants:    []string{"apps.alpha.ports[0].block", "apps.alpha.peer.port", "not a key in values.schema.json"},
		},
		{
			name:     "one block declared twice",
			manifest: port("      - block: torrent\n        row: torrent port\n      - block: torrent\n        row: sync port\n"),
			wants:    []string{"apps.alpha.ports[1].block", "declared twice"},
		},
		{
			name:     "one row printed twice",
			manifest: both,
			wants:    []string{"apps.beta.ports[0].row", "printed twice"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseMini(t, tc.manifest)
			if err == nil {
				t.Fatalf("the manifest was accepted:\n%s", tc.manifest)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error does not name %q: %v", want, err)
				}
			}
		})
	}
}

// The chart's node ports are the torrent clients' peer ports, Deluge's daemon port and
// Syncthing's sync port, each under the key its grant already holds: a live box's files
// do not change.
func TestTheChartsNodePortsAreTheTorrentAndSyncPorts(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	ports := cat.NodePorts()
	if len(ports) != 6 {
		t.Fatalf("the chart declares %d node ports, want qBittorrent's, Transmission's, rTorrent's, Deluge's two and Syncthing's", len(ports))
	}
	want := []NodePort{
		{App: "qbittorrent", Block: "torrent", Key: "apps.qbittorrent.torrent.port", Row: "qbittorrent torrent port"},
		{App: "transmission", Block: "torrent", Key: "apps.transmission.torrent.port", Row: "transmission torrent port"},
		{App: "rtorrent", Block: "torrent", Key: "apps.rtorrent.torrent.port", Row: "rtorrent torrent port"},
		{App: "deluge", Block: "torrent", Key: "apps.deluge.torrent.port", Row: "deluge torrent port"},
		{App: "deluge", Block: "thinClient", Key: "apps.deluge.thinClient.port", Row: "deluge daemon port"},
		{App: "syncthing", Block: "sync", Key: "apps.syncthing.sync.port", Row: "sync port"},
	}
	for i := range want {
		if ports[i] != want[i] {
			t.Fatalf("node ports[%d] = %+v, want %+v", i, ports[i], want[i])
		}
	}
}

// Every declared block needs the three grant rules that keep a user's values file
// out of a port on the node, and a values switch that is nobody else's: a new app
// cannot forget either half.
func TestEveryDeclaredPortHasItsGrantRules(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	ports := cat.NodePorts()
	if len(ports) == 0 {
		t.Fatal("the chart declares no node ports")
	}
	for _, p := range ports {
		block := "apps." + p.App + "." + p.Block
		for _, key := range []string{block + ".port", block + ".service.type"} {
			rule, ok := seedbox.GrantRule(strings.Split(key, "."))
			if !ok {
				t.Errorf("%s is not a grant key", key)
				continue
			}
			if rule.Whole || rule.Path != key {
				t.Errorf("%s is owned by %s (whole %v), want that one leaf", key, rule.Path, rule.Whole)
			}
		}
		key := block + ".service.annotations"
		rule, ok := seedbox.GrantRule(strings.Split(key, "."))
		if !ok {
			t.Errorf("%s is not a grant key", key)
			continue
		}
		if !rule.Whole || rule.Path != key {
			t.Errorf("%s is owned by %s (whole %v), want the block as a unit", key, rule.Path, rule.Whole)
		}
		// The port and its Service are the grant's; whether it is on the node at all
		// is the user's.
		if rule, ok := seedbox.GrantRule(strings.Split(block+".enabled", ".")); ok {
			t.Errorf("%s is a grant key (%s): allowing the app reserves the port, and the user opens or closes it", block+".enabled", rule.Path)
		}
	}
}

// A port block with no switch in the chart's schema is refused: it would be a port on
// the node nobody but root could close.
func TestAPortBlockNeedsItsValuesSwitch(t *testing.T) {
	values, schema := mini(t)
	var doc map[string]any
	if err := json.Unmarshal(schema, &doc); err != nil {
		t.Fatal(err)
	}
	apps, _ := doc["properties"].(map[string]any)["apps"].(map[string]any)["properties"].(map[string]any)
	alpha, _ := apps["alpha"].(map[string]any)["properties"].(map[string]any)
	torrent, _ := alpha["torrent"].(map[string]any)["properties"].(map[string]any)
	delete(torrent, "enabled")
	stripped, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	manifest := strings.Replace(miniManifest, "    description: the first app\n",
		"    description: the first app\n    ports:\n      - block: torrent\n        row: torrent port\n", 1)
	_, err = Parse("catalog.yaml", []byte(manifest), values, stripped)
	if err == nil {
		t.Fatal("a port block with no values switch was accepted")
	}
	for _, want := range []string{"apps.alpha.ports[0].block", "apps.alpha.torrent.enabled", "not a key in values.schema.json"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %q: %v", want, err)
		}
	}
}

func TestLoadNamesAMissingManifest(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"values.yaml", "values.schema.json"} {
		data, err := os.ReadFile(filepath.Join("testdata/mini", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), FileName) || !strings.Contains(err.Error(), dir) {
		t.Fatalf("error = %v, want it to name the missing file and the chart", err)
	}
}

func TestOversizeManifestIsRefused(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"values.yaml", "values.schema.json"} {
		data, err := os.ReadFile(filepath.Join("testdata/mini", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	big := append([]byte(miniManifest), []byte(strings.Repeat("# padding\n", MaxManifest/10))...)
	if err := os.WriteFile(filepath.Join(dir, FileName), big, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("error = %v, want a size refusal", err)
	}
}

// A question is checked against the schema the chart shipped, so a schema that
// reaches outside itself is refused, not chased.
func TestRefOutsideTheSchemaIsRefused(t *testing.T) {
	values, _ := mini(t)
	schema := `{"type":"object","properties":{"apps":{"type":"object","properties":{"alpha":{"$ref":"https://example.com/schema.json"}}}}}`
	manifest := strings.Replace(miniManifest, "key: apps.alpha.greeting", "key: apps.alpha.greeting", 1)
	_, err := Parse("catalog.yaml", []byte(manifest), values, []byte(schema))
	if err == nil || !strings.Contains(err.Error(), "only follows") {
		t.Fatalf("error = %v, want a refusal of the external reference", err)
	}
}

// `calls` is the list the chart inverts for the NetworkPolicy, so every name must
// be an app this chart has, and an app cannot list itself or a peer twice.
func TestCallsAreReadAndChecked(t *testing.T) {
	withCalls := func(calls string) string {
		return strings.Replace(miniManifest, "    default: true\n    questions:",
			"    default: true\n    calls: "+calls+"\n    questions:", 1)
	}
	cat, err := parseMini(t, withCalls("[beta]"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	alpha, _ := cat.App("alpha")
	if got := strings.Join(alpha.Calls, ","); got != "beta" {
		t.Fatalf("apps.alpha.calls = %q, want beta", got)
	}
	if beta, _ := cat.App("beta"); len(beta.Calls) != 0 {
		t.Fatalf("apps.beta.calls = %v, want none: an omitted list is an app that dials nothing", beta.Calls)
	}

	cases := []struct {
		name  string
		calls string
		wants []string
	}{
		{
			name:  "an app this chart does not have",
			calls: "[beta, gamma]",
			wants: []string{"apps.alpha.calls[1]", "gamma", "not an app"},
		},
		{
			name:  "itself",
			calls: "[alpha]",
			wants: []string{"apps.alpha.calls[0]", "cannot call itself"},
		},
		{
			name:  "the same peer twice",
			calls: "[beta, beta]",
			wants: []string{"apps.alpha.calls[1]", "listed twice"},
		},
		{
			name:  "an empty name",
			calls: `[""]`,
			wants: []string{"apps.alpha.calls[0]", "is empty"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parseMini(t, withCalls(c.calls))
			if err == nil {
				t.Fatalf("calls %s was accepted", c.calls)
			}
			for _, want := range c.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %v, want it to name %q", err, want)
				}
			}
		})
	}
}

// `requires` is what has to run for an app to work: each entry is a set of apps, one
// of which must be enabled. configure, apply and the chart all refuse a selection that
// leaves one unmet, so the rule is read here and nowhere else.
func TestRequiresIsReadAndChecked(t *testing.T) {
	withRequires := func(requires string) string {
		return strings.Replace(miniManifest, "    default: true\n    questions:",
			"    default: true\n    requires: "+requires+"\n    questions:", 1)
	}
	cat, err := parseMini(t, withRequires("[[beta]]"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	alpha, _ := cat.App("alpha")
	if len(alpha.Requires) != 1 || strings.Join(alpha.Requires[0], ",") != "beta" {
		t.Fatalf("apps.alpha.requires = %v, want one set naming beta", alpha.Requires)
	}
	if beta, _ := cat.App("beta"); len(beta.Requires) != 0 {
		t.Fatalf("apps.beta.requires = %v, want none: an omitted key needs nothing", beta.Requires)
	}

	// One line per unmet app, saying what it needs and the two ways to settle it.
	if got := cat.Unmet([]string{"alpha"}); len(got) != 1 ||
		got[0] != "alpha needs beta: switch beta on, or switch alpha off" {
		t.Fatalf("unmet = %q, want the one line naming alpha and beta", got)
	}
	for _, enabled := range [][]string{{"beta"}, {"alpha", "beta"}, {"beta", "gamma"}, nil} {
		if got := cat.Unmet(enabled); len(got) != 0 {
			t.Fatalf("unmet(%v) = %q, want none: alpha is not enabled", enabled, got)
		}
	}
}

// A set of alternatives is met by any one of its apps, and the sentence says so: the
// chart's Maintainerr runs against Plex or Jellyfin, so two of those is one
// requirement nothing satisfies when both are off.
func TestASetOfAlternativesNeedsAnyOne(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	got := cat.Unmet([]string{"maintainerr"})
	want := "maintainerr needs plex or jellyfin: switch one on, or switch maintainerr off"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("unmet = %q, want %q", got, want)
	}
	for _, enabled := range [][]string{{"maintainerr", "plex"}, {"maintainerr", "jellyfin"}} {
		if got := cat.Unmet(enabled); len(got) != 0 {
			t.Fatalf("unmet(%v) = %q, want none", enabled, got)
		}
	}
}

// A requirement that names no app of this chart can never be satisfied: the refusal
// names the entry, the position and the name, because a contributor edits that line.
func TestRequiresIsRefusedByName(t *testing.T) {
	withRequires := func(requires string) string {
		return strings.Replace(miniManifest, "    default: true\n    questions:",
			"    default: true\n    requires: "+requires+"\n    questions:", 1)
	}
	cases := []struct {
		name     string
		requires string
		wants    []string
	}{
		{"an app this chart does not have", "[[beta, gamma]]", []string{"apps.alpha.requires[0][1]", "gamma", "not an app"}},
		{"itself", "[[alpha]]", []string{"apps.alpha.requires[0][0]", "cannot require itself"}},
		{"an empty set", "[[]]", []string{"apps.alpha.requires[0]", "is empty"}},
		{"the same app twice", "[[beta, beta]]", []string{"apps.alpha.requires[0][1]", "listed twice"}},
		{"an empty name", `[[""]]`, []string{"apps.alpha.requires[0][0]", "is empty"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseMini(t, withRequires(tc.requires))
			if err == nil {
				t.Fatalf("requires %s was accepted", tc.requires)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error = %v, want it to name %q", err, want)
				}
			}
		})
	}
}

// `snapshot` is what box copies before an update and what a rollback deletes, so
// an absolute glob, one that walks up, or one that is not a pattern is refused at
// load. The messages are compared whole, so a contributor can act on the line.
func TestSnapshotGlobsAreReadAndChecked(t *testing.T) {
	withSnapshot := func(globs string) string {
		return strings.Replace(miniManifest, "    default: true\n    questions:",
			"    default: true\n    snapshot: "+globs+"\n    questions:", 1)
	}
	cat, err := parseMini(t, withSnapshot("[ app.db , db/db.sqlite3-wal ]"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	alpha, _ := cat.App("alpha")
	// The list is trimmed in place, so the copier runs what the loader checked.
	if got := strings.Join(alpha.Snapshot, ","); got != "app.db,db/db.sqlite3-wal" {
		t.Fatalf("apps.alpha.snapshot = %q, want the trimmed list", got)
	}
	if beta, _ := cat.App("beta"); len(beta.Snapshot) != 0 {
		t.Fatalf("apps.beta.snapshot = %v, want none: an omitted key is an app with nothing to restore", beta.Snapshot)
	}

	cases := []struct {
		name  string
		globs string
		want  string
	}{
		{
			name:  "empty",
			globs: `[""]`,
			want:  "apps.alpha.snapshot[0]: is empty; name a file under the app's config directory, or drop the entry",
		},
		{
			name:  "absolute",
			globs: `[/etc/passwd]`,
			want:  "apps.alpha.snapshot[0]: /etc/passwd: is absolute; an app's state is somewhere under its config directory",
		},
		{
			name:  "walks up",
			globs: `[../sonarr/sonarr.db]`,
			want:  `apps.alpha.snapshot[0]: ../sonarr/sonarr.db: has a ".." segment; a snapshot never leaves the app's config directory`,
		},
		{
			name:  "not clean",
			globs: `[./app.db]`,
			want:  `apps.alpha.snapshot[0]: ./app.db: is not a clean relative path (write "app.db")`,
		},
		{
			name:  "not a pattern",
			globs: `["app[.db"]`,
			want:  "apps.alpha.snapshot[0]: app[.db: is not a path.Match pattern: syntax error in pattern",
		},
		{
			name:  "twice",
			globs: `[app.db, app.db]`,
			want:  "apps.alpha.snapshot[1]: app.db is listed twice (also snapshot[0])",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseMini(t, withSnapshot(tc.globs))
			if err == nil {
				t.Fatalf("snapshot %s was accepted", tc.globs)
			}
			want := "catalog.yaml:\n  " + tc.want
			if err.Error() != want {
				t.Fatalf("error =\n%s\nwant\n%s", err, want)
			}
		})
	}
}

// Pins what each entry copies: the chart's statement of what an image upgrade can
// rewrite beyond going back. An app added without one fails here rather than
// shipping a snapshot that restores nothing.
func TestRealChartSnapshots(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	want := map[string]string{
		"qbittorrent":  "qBittorrent/qBittorrent.conf",
		"transmission": "settings.json,resume/*.resume,torrents/*",
		// The four files the daemon and the web UI read, the state a torrent's place and
		// save path live in, and the plugins' own state.
		"deluge":      "core.conf,web.conf,auth,hostlist.conf,state/*,plugins/*",
		"sonarr":      "sonarr.db,sonarr.db-wal,sonarr.db-shm,config.xml",
		"radarr":      "radarr.db,radarr.db-wal,radarr.db-shm,config.xml",
		"lidarr":      "lidarr.db,lidarr.db-wal,lidarr.db-shm,config.xml",
		"bazarr":      "config/config.yaml,db/bazarr.db,db/bazarr.db-wal,db/bazarr.db-shm",
		"sabnzbd":     "sabnzbd.ini",
		"nzbget":      "nzbget.conf",
		"filebrowser": "database.sqlite,database.sqlite-wal,database.sqlite-shm",
		"prowlarr":    "prowlarr.db,prowlarr.db-wal,prowlarr.db-shm,config.xml",
		// The settings file the chart owns keys in, and one JSON per indexer, which is
		// the credential or cookie it signs in with (internal/jackconf, internal/migrate/jackett).
		"jackett": "Jackett/ServerConfig.json,Jackett/Indexers/*.json",
		// The whole configuration, and the database beside it: history and stats an
		// upgrade may convert (internal/nzhconf, internal/migrate/nzbhydra2).
		"nzbhydra2": "nzbhydra.yml,database/nzbhydra.mv.db",
		"plex": "Library/Application Support/Plex Media Server/Preferences.xml," +
			"Library/Application Support/Plex Media Server/Plug-in Support/Databases/com.plexapp.plugins.library.db," +
			"Library/Application Support/Plex Media Server/Plug-in Support/Databases/com.plexapp.plugins.library.db-wal," +
			"Library/Application Support/Plex Media Server/Plug-in Support/Databases/com.plexapp.plugins.library.db-shm," +
			"Library/Application Support/Plex Media Server/Plug-in Support/Databases/com.plexapp.plugins.library.blobs.db," +
			"Library/Application Support/Plex Media Server/Plug-in Support/Databases/com.plexapp.plugins.library.blobs.db-wal," +
			"Library/Application Support/Plex Media Server/Plug-in Support/Databases/com.plexapp.plugins.library.blobs.db-shm",
		"tautulli":    "config.ini,tautulli.db,tautulli.db-wal,tautulli.db-shm",
		"seerr":       "settings.json,db/db.sqlite3,db/db.sqlite3-wal,db/db.sqlite3-shm",
		"qui":         "config.toml,qui.db,qui.db-wal,qui.db-shm",
		"autobrr":     "config.toml,autobrr.db,autobrr.db-wal,autobrr.db-shm",
		"flood":       "db/*.db,db/*/*.db,db/*/settings/*.db,flood.secret",
		"pbh":         "config.yml,persist/peerbanhelper-nt.db,persist/peerbanhelper-nt.db-wal,persist/peerbanhelper-nt.db-shm",
		"maintainerr": "maintainerr.sqlite,maintainerr.sqlite-wal,maintainerr.sqlite-shm",
		"netronome":   "config.toml,netronome.db,netronome.db-wal,netronome.db-shm",
		"jellyfin":    "config/*.xml,data/jellyfin.db,data/jellyfin.db-wal,data/jellyfin.db-shm",
		"emby":        "config/*.xml,data/library.db,data/library.db-wal,data/library.db-shm",
		// The database and its WAL companions, and the toml a source may have written
		// beside them; cache/ is artwork and transcodes the server rebuilds.
		"navidrome": "navidrome.db,navidrome.db-wal,navidrome.db-shm,navidrome.toml",
		// The identity in cert.pem and key.pem is deliberately absent: a peer knows this box by
		// it, so an update never rewrites it.
		"syncthing": "config.xml",
		// app.db is the settings and the users, and .key decrypts what is stored encrypted;
		// the library is on the data claim and the cache and the log are rebuilt.
		"calibre-web": "app.db,app.db-wal,app.db-shm,.key",
		// The settings file the chart owns keys in, and the badger store its invites,
		// users and profiles live in, with the older JSON files those migrate from.
		"jfa-go": "config.ini,db/*,*.json",
		// The session directory and the two rc files box seeds, and ruTorrent's own
		// profile: per-user settings and uploaded torrents, and the per-user plugin
		// choices under conf/users (internal/rtconf, internal/migrate/rtorrent).
		"rtorrent": "sessions/*,rtorrent.rc,rtorrent.preset.rc,rutorrent/share/users/*/settings/*,rutorrent/share/users/*/torrents/*,rutorrent/users/*/plugins.ini,rutorrent/users/*/plugins/*/conf.php",
	}
	for name, globs := range want {
		app, ok := cat.App(name)
		if !ok {
			t.Fatalf("%s is not in the catalog", name)
		}
		if got := strings.Join(app.Snapshot, ","); got != globs {
			t.Fatalf("apps.%s.snapshot = %s, want %s", name, got, globs)
		}
	}
	for _, app := range cat.Apps() {
		if _, ok := want[app.Name]; !ok {
			t.Fatalf("apps.%s has no snapshot list here: decide what an image upgrade can rewrite, add it to the chart and to this table", app.Name)
		}
	}
}

// Transmission is a second client a box may run beside qBittorrent: off by default,
// one instance, one peer port and no caller, and its snapshot is the state an upgrade
// can rewrite -- the session settings, the resume store and the torrent metadata.
func TestTheChartRunsTransmissionAsASecondTorrentClient(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	app, ok := cat.App("transmission")
	if !ok {
		t.Fatal("the chart's catalog has no transmission entry")
	}
	if app.Default || app.Instances {
		t.Fatalf("transmission: default %v, instances %v, want an opt-in single instance", app.Default, app.Instances)
	}
	if app.Login != "" && app.Login != LoginPortal {
		t.Fatalf("transmission login = %q, want the box's portal login", app.Login)
	}
	if len(app.Ports) != 1 || app.Ports[0] != (Port{Block: "torrent", Row: "transmission torrent port"}) {
		t.Fatalf("transmission ports = %+v, want its one peer port", app.Ports)
	}
	if got := strings.Join(app.Snapshot, ","); got != "settings.json,resume/*.resume,torrents/*" {
		t.Fatalf("transmission snapshot = %s, want settings.json, resume/*.resume, torrents/*", got)
	}
}

// The shipped chart's requirements: an app that needs another to work says so here, and
// the wiring Job's own refusals are the proof it does. An app added without its
// requirement fails this table rather than the Job.
func TestRealChartRequires(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	want := map[string]string{
		"tautulli":    "plex",
		"maintainerr": "plex,jellyfin",
		"flood":       "rtorrent,qbittorrent,transmission,deluge",
		"jfa-go":      "jellyfin",
		"bazarr":      "sonarr,radarr",
		"seerr":       "plex,jellyfin",
	}
	for name, requires := range want {
		app, ok := cat.App(name)
		if !ok {
			t.Fatalf("%s is not in the catalog", name)
		}
		var groups []string
		for _, group := range app.Requires {
			groups = append(groups, strings.Join(group, ","))
		}
		if got := strings.Join(groups, ";"); got != requires {
			t.Fatalf("apps.%s.requires = %q, want %q", name, got, requires)
		}
	}
	for _, app := range cat.Apps() {
		if _, ok := want[app.Name]; !ok && len(app.Requires) > 0 {
			t.Fatalf("apps.%s.requires = %v: decide what it needs, add it to the chart and to this table", app.Name, app.Requires)
		}
	}
}

// The catalog's lists are what the chart's NetworkPolicy is derived from, so this
// pins the edges a shipped release got wrong (Seerr into the Arrs, everything
// Maintainerr calls, autobrr into qui, qui into the Arrs) and the ones an operator
// sets up by hand (an Arr's Connect, a second media server, autobrr's usenet
// action). A name here is also an app that must exist.
func TestRealChartCallsAreTheReleaseEdges(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	want := map[string]string{
		"sonarr":       "deluge,jackett,jellyfin,nzbget,nzbhydra2,plex,prowlarr,qbittorrent,qui,rtorrent,sabnzbd,transmission",
		"radarr":       "deluge,jackett,jellyfin,nzbget,nzbhydra2,plex,prowlarr,qbittorrent,qui,rtorrent,sabnzbd,transmission",
		"lidarr":       "deluge,jackett,jellyfin,nzbget,nzbhydra2,plex,prowlarr,qbittorrent,qui,rtorrent,sabnzbd,transmission",
		"bazarr":       "jellyfin,plex,radarr,sonarr",
		"prowlarr":     "deluge,jackett,lidarr,nzbget,nzbhydra2,qbittorrent,radarr,rtorrent,sabnzbd,sonarr,transmission",
		"tautulli":     "plex",
		"seerr":        "jellyfin,plex,radarr,sonarr,tautulli",
		"nzbhydra2":    "jackett,lidarr,nzbget,prowlarr,radarr,sabnzbd,sonarr",
		"qui":          "jackett,nzbhydra2,prowlarr,qbittorrent,radarr,sonarr",
		"autobrr":      "deluge,jackett,lidarr,nzbget,nzbhydra2,prowlarr,qbittorrent,qui,radarr,rtorrent,sabnzbd,sonarr,transmission",
		"flood":        "deluge,qbittorrent,rtorrent,transmission",
		"pbh":          "qbittorrent",
		"transmission": "pbh",
		"rtorrent":     "",
		"maintainerr":  "jellyfin,plex,qbittorrent,radarr,seerr,sonarr,tautulli,transmission",
	}
	for name, edges := range want {
		app, ok := cat.App(name)
		if !ok {
			t.Fatalf("%s is not in the catalog", name)
		}
		got := append([]string(nil), app.Calls...)
		sort.Strings(got)
		if strings.Join(got, ",") != edges {
			t.Fatalf("apps.%s.calls = %v, want %s", name, got, edges)
		}
	}
	// The apps that are only ever called.
	for _, name := range []string{"qbittorrent", "plex", "jellyfin", "sabnzbd", "jackett", "nzbget", "rtorrent"} {
		if app, _ := cat.App(name); len(app.Calls) != 0 {
			t.Fatalf("apps.%s.calls = %v, want none: it is a callee, not a caller", name, app.Calls)
		}
	}
	// Every name resolves to a catalog app and never to its own entry: the same
	// rules Load enforces, asserted over the shipped file.
	for _, app := range cat.Apps() {
		for _, call := range app.Calls {
			if call == app.Name {
				t.Fatalf("apps.%s calls itself", app.Name)
			}
			if _, ok := cat.App(call); !ok {
				t.Fatalf("apps.%s calls %q, which is not a catalog app", app.Name, call)
			}
		}
	}
}

// pickerNames is the app picker's order, as the catalogue names it.
func pickerNames(t *testing.T, cat *Catalog) string {
	t.Helper()
	var names []string
	for _, app := range cat.PickerApps() {
		names = append(names, app.Name)
	}
	return strings.Join(names, ",")
}

// pickerGroups is the order of the groups the picker shows: one entry per block,
// so a group split in two reads twice.
func pickerGroups(t *testing.T, cat *Catalog) string {
	t.Helper()
	var groups []string
	for _, app := range cat.PickerApps() {
		if n := len(groups); n > 0 && groups[n-1] == app.Group {
			continue
		}
		groups = append(groups, app.Group)
	}
	return strings.Join(groups, ",")
}

// The picker reads its order from the catalog's own `groups:` line, so a role is
// never split and no order lives in box.
func TestThePickerFollowsTheGroupsList(t *testing.T) {
	cat, err := parseMini(t, "groups: [media, library]\n"+miniManifest)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := pickerNames(t, cat); got != "beta,alpha" {
		t.Fatalf("picker = %s, want media's beta before library's alpha", got)
	}
	// The manifest order stays what everything else reads.
	if got := strings.Join(cat.Names(), ","); got != "alpha,beta" {
		t.Fatalf("Names = %s, want the manifest's own order", got)
	}
}

// The chart's own order: the torrent clients, then usenet, then the Arrs, the
// indexers, the media servers and companions, the tools (docs/box.md's group
// table). Every group is one block -- the Arrs are not split around the tools.
func TestTheChartsPickerIsOneRoleAtATime(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	if got := pickerGroups(t, cat); got != "torrent,usenet,library,indexers,media,tools" {
		t.Fatalf("picker groups = %s, want one block per role", got)
	}
	// Each block opens with the app the catalog has first in that group.
	var firsts []string
	last := ""
	for _, app := range cat.PickerApps() {
		if app.Group == last {
			continue
		}
		last = app.Group
		firsts = append(firsts, app.Name)
	}
	if got := strings.Join(firsts, ","); got != "qbittorrent,sabnzbd,sonarr,prowlarr,plex,filebrowser" {
		t.Fatalf("the blocks open with %s, want each group's first app in catalog order", got)
	}
}

// A chart that lists no groups still shows a role at a time: the groups take the
// order their first app appears in, so the picker keeps no list of its own.
func TestAChartWithoutAGroupsListOrdersByFirstAppearance(t *testing.T) {
	values, schema, raw := chartFiles(t)
	stripped := strings.Replace(string(raw), "groups: [torrent, usenet, library, indexers, media, tools]\n", "", 1)
	if stripped == string(raw) {
		t.Fatal("the chart's catalog has no groups line to strip")
	}
	cat, err := Parse("catalog.yaml", []byte(stripped), values, schema)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	// The catalog's apps open with a torrent client, then an Arr, then an indexer,
	// then a media server, then sabnzbd (usenet), then a tool: first appearance is
	// that order.
	if got := pickerGroups(t, cat); got != "torrent,library,indexers,media,usenet,tools" {
		t.Fatalf("picker groups = %s, want the order each group's first app appears in", got)
	}
}

// chartFiles reads the chart's catalog, values.yaml and schema.
func chartFiles(t *testing.T) ([]byte, []byte, []byte) {
	t.Helper()
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("..", "..", "charts", "s5n", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	return read("values.yaml"), read("values.schema.json"), read(FileName)
}

// The groups list is checked against the apps: every group an app names is listed
// once, and every listed group holds an app.
func TestTheGroupsListIsChecked(t *testing.T) {
	cases := []struct {
		name, groups string
		wants        []string
	}{
		{"an app's group is left out", "groups: [library]\n", []string{"apps.beta.group: media is not in the manifest's groups: list"}},
		{"a listed group holds no app", "groups: [library, media, tools]\n", []string{"groups[2]: tools is the group of no app"}},
		{"a group listed twice", "groups: [library, media, media]\n", []string{"groups[2]: media is listed twice (also groups[1])"}},
		{"an empty entry", "groups: [library, media, \"\"]\n", []string{"groups[2]: is empty"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseMini(t, tc.groups+miniManifest)
			if err == nil {
				t.Fatalf("the manifest was accepted:\n%s", tc.groups)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error does not name %q: %v", want, err)
				}
			}
		})
	}
}
