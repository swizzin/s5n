package release

import (
	"fmt"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// transcriptChanges is the shape a real 0.6 -> 0.7 update printed: the chart
// defaults of an app that is off, one line per leaf key, beside the changes to an
// app that runs and one key that is no app's.
func transcriptChanges() []seedbox.Change {
	var out []seedbox.Change
	add := func(path string, v any) {
		out = append(out, seedbox.Change{Path: path, Kind: seedbox.Added, New: v})
	}
	// Off in both documents: the chart's defaults, key by key.
	for _, app := range []string{"bazarr", "lidarr"} {
		for _, key := range []string{
			"enabled", "env", "image.variant", "instances[0].category",
			"instances[0].enabled", "instances[0].suffix", "port", "resources",
			"rewritePath", "instances[1].enabled",
		} {
			add("apps."+app+"."+key, "x")
		}
	}
	// On in both: its derived list is the box's, not a default of an app nothing runs.
	for i, cidr := range []string{"10.244.0.0/32", "10.244.0.2/31", "10.244.0.4/30"} {
		add(fmt.Sprintf("apps.qbittorrent.authBypass[%d]", i), cidr)
	}
	// Turned off in this run: listed in full.
	out = append(out, seedbox.Change{Path: "apps.sabnzbd.enabled", Kind: seedbox.Changed, Old: true, New: false})
	add("apps.sabnzbd.port", 8080)
	// Turned on in this run: listed in full.
	out = append(out, seedbox.Change{Path: "apps.jellyfin.enabled", Kind: seedbox.Changed, Old: false, New: true})
	add("apps.jellyfin.port", 8096)
	// On in both, and one key that is no app's at all.
	add("apps.seerr.instances[0].enabled", true)
	add("login", "core")
	return out
}

// transcriptValues is the effective values the transcript was diffed with, and
// the release it was diffed from.
func transcriptValues() (values, deployed map[string]any) {
	values = map[string]any{
		"apps": map[string]any{
			"bazarr":      map[string]any{"enabled": false},
			"lidarr":      map[string]any{"enabled": false},
			"qbittorrent": map[string]any{"enabled": true},
			"sabnzbd":     map[string]any{"enabled": false},
			"jellyfin":    map[string]any{"enabled": true},
			"seerr":       map[string]any{"enabled": true},
		},
		"login": "core",
	}
	deployed = map[string]any{
		"apps": map[string]any{
			"qbittorrent": map[string]any{"enabled": true},
			"sabnzbd":     map[string]any{"enabled": true},
			"jellyfin":    map[string]any{"enabled": false},
			"seerr":       map[string]any{"enabled": true},
		},
	}
	return values, deployed
}

func TestAnOffAppsDefaultsFoldToOneRowEach(t *testing.T) {
	changes := transcriptChanges()
	values, deployed := transcriptValues()

	items := changeItems(changes, values, deployed)

	want := []string{
		"+ apps.bazarr: off · 10 changes",
		"+ apps.lidarr: off · 10 changes",
		`+ apps.qbittorrent.authBypass[0]: "10.244.0.0/32"`,
		`+ apps.qbittorrent.authBypass[1]: "10.244.0.2/31"`,
		`+ apps.qbittorrent.authBypass[2]: "10.244.0.4/30"`,
		"~ apps.sabnzbd.enabled: true -> false",
		"+ apps.sabnzbd.port: 8080",
		"~ apps.jellyfin.enabled: false -> true",
		"+ apps.jellyfin.port: 8096",
		"+ apps.seerr.instances[0].enabled: true",
		`+ login: "core"`,
	}
	if got := strings.Join(texts(items), "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("plan:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	// The diff itself is every change: the apply writes them all.
	if n := len(changes); n != 29 {
		t.Fatalf("the fixture changed: %d changes, want 29", n)
	}
}

func TestAFoldedAppsRowTakesTheMarkOfItsKinds(t *testing.T) {
	values := map[string]any{"apps": map[string]any{"lidarr": map[string]any{"enabled": false}}}
	cases := []struct {
		name    string
		changes []seedbox.Change
		mark    say.Mark
	}{
		{
			name: "every change is added",
			changes: []seedbox.Change{
				{Path: "apps.lidarr.enabled", Kind: seedbox.Added, New: false},
				{Path: "apps.lidarr.port", Kind: seedbox.Added, New: 8686},
			},
			mark: say.Install,
		},
		{
			name: "every change is removed",
			changes: []seedbox.Change{
				{Path: "apps.lidarr.env", Kind: seedbox.Removed, Old: map[string]any{}},
				{Path: "apps.lidarr.port", Kind: seedbox.Removed, Old: 8686},
			},
			mark: say.Remove,
		},
		{
			name: "the kinds are mixed",
			changes: []seedbox.Change{
				{Path: "apps.lidarr.enabled", Kind: seedbox.Added, New: false},
				{Path: "apps.lidarr.port", Kind: seedbox.Changed, Old: 8686, New: 8687},
			},
			mark: say.Change,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			items := changeItems(tc.changes, values, map[string]any{})
			if len(items) != 1 {
				t.Fatalf("plan is %d items, want one: %v", len(items), texts(items))
			}
			if items[0].Mark != tc.mark {
				t.Fatalf("mark = %q, want %q", items[0].Mark, tc.mark)
			}
			if want := "apps.lidarr: off · 2 changes"; items[0].Text != want {
				t.Fatalf("text = %q, want %q", items[0].Text, want)
			}
		})
	}
}

// An app box always runs has no enabled key to read, so its keys stay listed: no
// chart has one today, and a missing key must not read as "off".
func TestAnAppWithNoEnabledKeyIsNeverFolded(t *testing.T) {
	changes := []seedbox.Change{
		{Path: "apps.foo.port", Kind: seedbox.Added, New: 1234},
		{Path: "apps.foo.resources", Kind: seedbox.Added, New: map[string]any{}},
	}
	values := map[string]any{"apps": map[string]any{"foo": map[string]any{"port": 1234}}}
	deployed := map[string]any{"apps": map[string]any{"foo": map[string]any{}}}

	items := changeItems(changes, values, deployed)

	want := []string{"+ apps.foo.port: 1234", "+ apps.foo.resources: {}"}
	if got := strings.Join(texts(items), "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("plan:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

// texts is a plan's rows as they print, mark and text, so a screen compares as lines.
func texts(items []say.Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = string(it.Mark) + " " + it.Text
	}
	return out
}
