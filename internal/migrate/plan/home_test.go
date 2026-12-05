package plan

import (
	"strings"
	"testing"
)

// Syncthing stores a folder that lives in its home as ~/<name>: the home is the
// image's, so a rewrite is the home joined with the rest and never a guess.
func TestExpandHomeIsTheSourceImagesHome(t *testing.T) {
	tests := []struct {
		home, stored, want string
		ok                 bool
	}{
		{"/var/syncthing", "~/Ace", "/var/syncthing/Ace", true},
		{"/var/syncthing", "~/Switch Games", "/var/syncthing/Switch Games", true},
		{"/var/syncthing", "~/a/b", "/var/syncthing/a/b", true},
		{"/var/syncthing", "~", "/var/syncthing", true},
		{"/config", "~/Sync", "/config/Sync", true},
		{"/var/syncthing", "/var/syncthing/Ace", "/var/syncthing/Ace", true},
		{"/var/syncthing", "relative/Ace", "relative/Ace", true},
		{"/var/syncthing", "", "", true},
		// A path that says ~ and an image that names no home is not a path box
		// can settle: the caller blocks instead of inventing /root or $HOME.
		{"", "~/Ace", "~/Ace", false},
		{"", "~", "~", false},
	}
	for _, tt := range tests {
		got, ok := ExpandHome(tt.home, tt.stored)
		if got != tt.want || ok != tt.ok {
			t.Errorf("ExpandHome(%q, %q) = %q, %v; want %q, %v", tt.home, tt.stored, got, ok, tt.want, tt.ok)
		}
	}
}

// The home is what apply renames a folder out of, so it is an absolute path on
// the host, as the config directory beside it is.
func TestAPlanRefusesARelativeHome(t *testing.T) {
	doc := `version: 2
apps:
  syncthing:
    kind: kubernetes
    source: syncthing
    config: /srv/apps/syncthing/config
    home: var/syncthing
    homeHost: /srv/apps/syncthing
    paths:
      - from: /var/syncthing/config
        to: /config
`
	_, err := Parse([]byte(doc))
	if err == nil {
		t.Fatal("the plan accepted a home that is not an absolute path")
	}
	if !strings.Contains(err.Error(), "home") {
		t.Errorf("the refusal does not name the field: %v", err)
	}
}

// A plan with a home reads back as it was written: apply renames out of it.
func TestAPlanCarriesTheHome(t *testing.T) {
	doc := `version: 2
apps:
  syncthing:
    kind: kubernetes
    source: syncthing
    config: /srv/apps/syncthing/config
    home: /var/syncthing
    homeHost: /srv/apps/syncthing
    paths:
      - from: /var/syncthing/config
        to: /config
      - from: /var/syncthing/Ace
        to: /data/sync/Ace
`
	p, err := Parse([]byte(doc))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	app := p.Apps["syncthing"]
	if app.Home != "/var/syncthing" || app.HomeHost != "/srv/apps/syncthing" {
		t.Errorf("home = %q on %q, want /var/syncthing on /srv/apps/syncthing", app.Home, app.HomeHost)
	}
}
