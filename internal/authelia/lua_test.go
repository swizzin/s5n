package authelia

import (
	"bytes"
	"strings"
	"testing"
)

// The stylesheet is the resolved theme's own palette: the s5n dark page carries
// the s5n accent, and another theme carries its own, so the page, the mark and
// the favicon cannot drift apart.
func TestLoginStylesheetIsTheTheme(t *testing.T) {
	cases := []struct{ theme, wantPrimary, wantBG string }{
		{"s5n", "#3dd6b5", "#11161b"},
		{"s5n-light", "#0b7f6c", "#f6f8f9"},
		{"catppuccin-mocha", "#cba6f7", "#1e1e2e"},
		{"dracula-alucard", "", ""},
	}
	for _, c := range cases {
		lt, err := ResolveTheme(c.theme)
		if err != nil {
			t.Fatalf("%s: %v", c.theme, err)
		}
		css := LoginStylesheet(lt)
		if c.wantPrimary != "" && !strings.Contains(css, "--primary: "+c.wantPrimary+";") {
			t.Errorf("%s: the dark block does not carry its accent %s:\n%s", c.theme, c.wantPrimary, css)
		}
		if c.wantBG != "" && !strings.Contains(css, "--background: "+c.wantBG+";") {
			t.Errorf("%s: the page does not carry its ground %s", c.theme, c.wantBG)
		}
		if got := strings.Count(css, "--primary:"); got != 2 {
			t.Errorf("%s: %d primary tokens, want one per variant", c.theme, got)
		}
		for _, forbidden := range []string{"url(", "@import"} {
			if strings.Contains(css, forbidden) {
				t.Errorf("%s: the stylesheet fetches %q, which the CSP's font-src does not admit", c.theme, forbidden)
			}
		}
	}
}

// The s5n pair's dark side is the page a pair name resolves to, so a file that
// leaves `theme:` out gets the mint accent.
func TestLoginStylesheetOfTheDefaultTheme(t *testing.T) {
	lt, err := ResolveTheme("")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(LoginStylesheet(lt), "--primary: #3dd6b5;") {
		t.Fatal("the default login page does not carry the s5n accent")
	}
}

// The filter carries the stylesheet itself and answers it: without the filter the
// path falls through to Authelia's SPA as text/html, and the browser refuses it.
func TestLoginLuaCarriesTheStylesheet(t *testing.T) {
	lt, err := ResolveTheme("s5n")
	if err != nil {
		t.Fatal(err)
	}
	script, err := LoginLua(lt)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`local CSS_PATH = "/auth/s5n-login.css"`,
		"CSS = [==[",
		"--primary: #3dd6b5;",
		"envoy_on_request",
		"envoy_on_response",
		`string.find(html, "</head>", 1, true)`,
		"h:remove(\"etag\")",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the filter does not contain %q", want)
		}
	}
	if strings.Contains(script, "__S5N_CSS__") {
		t.Error("the stylesheet marker was not replaced")
	}
}

// The filter and its ConfigMap are written only for a controller that serves Lua,
// and the policy names the route and the ConfigMap the login wrote.
func TestRenderedFilterAndPolicy(t *testing.T) {
	lt, err := ResolveTheme("s5n")
	if err != nil {
		t.Fatal(err)
	}
	script, err := LoginLua(lt)
	if err != nil {
		t.Fatal(err)
	}
	withLua := testManifests()
	withLua.Lua = script
	manifests, err := RenderManifests(withLua)
	if err != nil {
		t.Fatalf("RenderManifests: %v", err)
	}
	cm := docOfKind(t, manifests, "ConfigMap")
	data, _ := cm["data"].(map[string]any)
	if data["lua"] != script {
		t.Fatal("the ConfigMap's lua key is not the rendered filter")
	}
	policy := docOfKind(t, manifests, "EnvoyExtensionPolicy")
	spec, _ := policy["spec"].(map[string]any)
	refs, _ := spec["targetRefs"].([]any)
	if len(refs) != 1 {
		t.Fatalf("targetRefs = %v", spec["targetRefs"])
	}
	ref, _ := refs[0].(map[string]any)
	if ref["kind"] != "HTTPRoute" || ref["name"] != RouteName {
		t.Errorf("the filter targets %v, want HTTPRoute %s", ref, RouteName)
	}
	lua, _ := spec["lua"].([]any)
	entry, _ := lua[0].(map[string]any)
	ref2, _ := entry["valueRef"].(map[string]any)
	if ref2["kind"] != "ConfigMap" || ref2["name"] != LuaConfigMapName {
		t.Errorf("the filter reads %v, want ConfigMap %s", ref2, LuaConfigMapName)
	}

	// Without the script the page is stock: neither object is written.
	off, err := RenderManifests(testManifests())
	if err != nil {
		t.Fatalf("RenderManifests: %v", err)
	}
	for _, kind := range []string{"EnvoyExtensionPolicy"} {
		if bytes.Contains(off, []byte("kind: "+kind)) {
			t.Errorf("a login with Lua off renders a %s", kind)
		}
	}
	if bytes.Contains(off, []byte("s5n-login-lua")) {
		t.Error("a login with Lua off renders the filter's objects")
	}
}
