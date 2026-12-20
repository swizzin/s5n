package main

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/say"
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

// allow loads through the same strict seedbox loader as every append: an old or
// no-allow grant is refused before any kubeconfig read or grant edit.
func TestAllowLoadRefusesOldAndNoAllowGrants(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{
			name: "an old grant",
			body: "namespace: testbox\ngateway:\n  host: box.example.com\napps:\n  sonarr:\n    enabled: false\n",
			want: "apps.sonarr.enabled",
		},
		{
			name: "no allow list",
			body: "namespace: testbox\ngateway:\n  host: box.example.com\n",
			want: "allow is missing",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			grant := filepath.Join(dir, "grant.yaml")
			values := filepath.Join(dir, "values.yaml")
			if err := os.WriteFile(grant, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(values, []byte("apps:\n  sonarr:\n    enabled: true\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			fs := flag.NewFlagSet("allow", flag.ContinueOnError)
			o := addAppFlags(fs, false, true)
			*o.grantPath = grant
			*o.valuesPath = values
			*o.kubeconfig = filepath.Join(dir, "no-such-kubeconfig")
			_, err := loadAppFiles(context.Background(), o, &say.Plain{W: &bytes.Buffer{}}, filepath.Join(dir, "cluster.yaml"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("loadAppFiles = %v, want a refusal naming %q", err, tc.want)
			}
			got, _ := os.ReadFile(grant)
			if string(got) != tc.body {
				t.Fatalf("the refused allow rewrote the grant:\n%s", got)
			}
		})
	}
}
