package main

import (
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/seedbox"
)

// The allow list a command writes: a word is added, and a disallow never leaves a
// group behind that would allow the app it took back.
func TestAllowAfter(t *testing.T) {
	cat, err := catalog.Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	apps := func(names ...string) []string { return names }
	cases := []struct {
		name  string
		words []string
		word  string
		apps  []string
		allow bool
		want  []string
	}{
		{
			name:  "an app is added beside what is there",
			words: []string{"torrent"},
			word:  "plex",
			apps:  apps("plex"),
			allow: true,
			want:  []string{"torrent", "plex"},
		},
		{
			name:  "the same app twice changes nothing",
			words: []string{"all"},
			word:  "plex",
			apps:  apps("plex"),
			allow: true,
			want:  []string{"all"},
		},
		{
			name:  "taking one app out of all leaves the rest by name",
			words: []string{"all"},
			word:  "plex",
			apps:  apps("plex"),
			allow: false,
			want:  allButOne(cat, "plex"),
		},
		{
			name:  "taking a group out leaves that group's other apps by name",
			words: []string{"media"},
			word:  "media",
			apps:  apps(catGroup(cat, "media")...),
			allow: false,
			want:  []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := allowAfter(tc.words, tc.word, tc.apps, tc.allow, cat)
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("allow = %v, want %v", got, tc.want)
			}
		})
	}
}

// allButOne is every catalog app but one, in manifest order: what `all` becomes when
// root takes one app back, so nothing else widens or narrows.
func allButOne(cat *catalog.Catalog, skip string) []string {
	var out []string
	for _, name := range cat.Names() {
		if name != skip {
			out = append(out, name)
		}
	}
	return out
}

func catGroup(cat *catalog.Catalog, group string) []string {
	var out []string
	for _, app := range cat.Apps() {
		if app.Group == group {
			out = append(out, app.Name)
		}
	}
	return out
}

// An --instance value names one workload, however the person spells it.
func TestTargetNamesOneWorkload(t *testing.T) {
	for _, tc := range []struct{ app, instance, want string }{
		{"sonarr", "", "sonarr"},
		{"sonarr", "sonarr", "sonarr"},
		{"sonarr", "4k", "sonarr-4k"},
		{"sonarr", "sonarr-4k", "sonarr-4k"},
	} {
		if got := target(tc.app, tc.instance).Name(); got != tc.want {
			t.Errorf("target(%q, %q) = %q, want %q", tc.app, tc.instance, got, tc.want)
		}
	}
}

// The values' box-only key is box's word, never the chart's: one name, so a
// command and the merge cannot disagree.
func TestTheValuesRunKeyIsBoxs(t *testing.T) {
	if seedbox.ValuesRunKey != "run" {
		t.Fatalf("values run key = %q", seedbox.ValuesRunKey)
	}
}
