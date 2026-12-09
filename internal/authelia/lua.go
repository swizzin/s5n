package authelia

import (
	"errors"
	"fmt"
	"strings"

	"github.com/swizzin/s5n/internal/theme"
)

// ErrLua says the filter cannot be written, which is a box bug rather than
// anything an operator did.
var ErrLua = errors.New("authelia lua filter")

// LuaStylePath is the same-origin stylesheet the filter answers and links. It
// sits under /auth, which Authelia's access_control lets through without a login.
const LuaStylePath = "/auth/s5n-login.css"

// LoginStylesheet writes the login page's palette as Authelia's own CSS custom
// properties (internal/server/gen.go, the 4.39 UI), one block per variant of the
// theme pair. The mark and this page therefore share one palette: a theme whose
// light side is pinned still paints a light browser's page in it.
func LoginStylesheet(t LoginTheme) string {
	var b strings.Builder
	writeTokens(&b, ":root,\n[data-theme=\"light\"]", t.Pair.Light.Palette, true)
	b.WriteString("\n")
	writeTokens(&b, "[data-theme=\"dark\"]", t.Pair.Dark.Palette, false)
	b.WriteString(`
body {
  font-family: var(--font-sans);
}

/* The form as a card: Authelia draws it straight on the page. #first-factor-stage
   is a hook Authelia's own end-to-end tests keep. */
#first-factor-stage > div > div {
  background: var(--card);
  border: 1px solid var(--border);
  border-radius: calc(var(--radius) * 2);
  padding: 1.5rem;
}

/* A field reads as recessed into the card rather than as text floating in it. */
input[data-slot="floating-input"] {
  background: color-mix(in oklab, var(--card) 72%, black);
}

[data-theme="light"] input[data-slot="floating-input"] {
  background: #ffffff;
}

/* The one hardcoded colour in the portal: the "Powered by Authelia" line. */
a[href="https://www.authelia.com"] {
  color: var(--muted-foreground);
}

/* The mark, drawn as the page's own loading glyph, in the accent. */
#UserSvg {
  fill: var(--primary);
  opacity: 0.85;
}
`)
	return b.String()
}

// writeTokens is one variant's block. Only the palette's eight colours are the
// input; every other token is its own pair's or a mix of two of them, so a page
// cannot carry a colour its theme does not.
func writeTokens(b *strings.Builder, selector string, p theme.Palette, light bool) {
	card := p.Dim
	if light {
		card = "#ffffff"
	}
	hex := func(s string) string { return strings.ToLower(s) }
	fmt.Fprintf(b, `%s {
  --background: %s;
  --foreground: %s;
  --card: %s;
  --card-foreground: %s;
  --popover: %s;
  --popover-foreground: %s;
  --primary: %s;
  --primary-foreground: %s;
  --secondary: %s;
  --secondary-foreground: %s;
  --muted: %s;
  --muted-foreground: %s;
  --accent: %s;
  --accent-foreground: %s;
  --destructive: %s;
  --destructive-foreground: %s;
  --success: %s;
  --success-foreground: %s;
  --border: color-mix(in oklab, %s 15%%, transparent);
  --input: color-mix(in oklab, %s 15%%, transparent);
  --ring: %s;
  --radius: 0.5rem;
  --custom-icon: color-mix(in oklab, %s 15%%, transparent);
  --custom-loading-bar: %s;
  --divider: color-mix(in oklab, %s 12%%, transparent);
  --font-sans: ui-sans-serif, system-ui, -apple-system, "Segoe UI", Roboto,
    "Helvetica Neue", Arial, sans-serif;
  color-scheme: %s;
}
`,
		selector,
		hex(p.BG), hex(p.FG), hex(card), hex(p.FG), hex(card), hex(p.FG),
		hex(p.Accent), hex(p.OnAccent), hex(p.Dim), hex(p.FG), hex(p.Dim),
		hex(p.Muted), hex(p.Dim), hex(p.FG),
		hex(p.Bad), hex(p.OnAccent), hex(p.Good), hex(p.OnAccent),
		hex(p.FG), hex(p.FG), hex(p.Accent), hex(p.FG),
		hex(p.Accent), hex(p.FG),
		map[bool]string{true: "light", false: "dark"}[light])
}

// luaFilter is the Envoy Lua filter as it ships, with the stylesheet spliced into
// its long string. It only adds a stylesheet: the CSP is Authelia's and 'self'
// admits a same-origin sheet.
const luaFilter = `-- s5n's look on Authelia's portal, one Envoy Lua filter on the login's route.
-- Reads what Authelia sent, answers the stylesheet, adds one <link> to the HTML,
-- and changes nothing else: no request value is reflected, the CSP header is
-- untouched, and only a text/html 200 is rewritten.
--
-- Envoy's Lua is 5.1 (LuaJIT); respond ends the request, and reading the response
-- body buffers it, so this filter must never attach to a streaming route.

local CSS_PATH = "/auth/s5n-login.css"
local LINK = '<link rel="stylesheet" href="' .. CSS_PATH .. '">'

local CSS
CSS = [==[
__S5N_CSS__]==]

function envoy_on_request(request_handle)
  local h = request_handle:headers()
  if h:get(":path") ~= CSS_PATH then
    return
  end

  local method = h:get(":method")
  if method ~= "GET" and method ~= "HEAD" then
    request_handle:respond({ [":status"] = "405", ["allow"] = "GET, HEAD" }, "")
    return
  end

  request_handle:respond({
    [":status"] = "200",
    ["content-type"] = "text/css; charset=utf-8",
    ["cache-control"] = "public, max-age=3600",
    ["x-content-type-options"] = "nosniff",
  }, method == "HEAD" and "" or CSS)
end

function envoy_on_response(response_handle)
  local h = response_handle:headers()
  if h:get(":status") ~= "200" then
    return
  end

  local ct = h:get("content-type")
  if not ct or not string.find(string.lower(ct), "text/html", 1, true) then
    return
  end

  -- Compressed bytes are not HTML this filter can read; the portal does not
  -- compress (measured), and a route that turns compression on would have to be
  -- excluded from this filter rather than handled here.
  if h:get("content-encoding") then
    return
  end

  local body = response_handle:body()
  if not body then
    return
  end
  local html = body:getBytes(0, body:length())
  if not html or string.find(html, CSS_PATH, 1, true) then
    return
  end

  local at = string.find(html, "</head>", 1, true)
  if not at then
    return
  end

  local out = string.sub(html, 1, at - 1) .. LINK .. string.sub(html, at)
  body:setBytes(out)
  h:replace("content-length", string.format("%d", #out))
  -- The rewritten document is no longer the one any validator describes.
  h:remove("etag")
end
`

// LoginLua is the filter box writes for a theme: the stylesheet is that theme's
// palette, so the page, the mark and the favicon cannot disagree. A CSS long-string
// terminator would end the script early, which box refuses rather than mangle.
func LoginLua(t LoginTheme) (string, error) {
	css := LoginStylesheet(t)
	if strings.Contains(css, "]==]") {
		return "", fmt.Errorf("%w: the stylesheet contains the Lua long-string terminator", ErrLua)
	}
	return strings.Replace(luaFilter, "__S5N_CSS__", css, 1), nil
}
