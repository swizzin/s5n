package main

import (
	"slices"
	"testing"
)

func TestOlderVersion(t *testing.T) {
	for _, c := range []struct {
		name, old, now string
		want           bool
	}{
		{"same", "4.0.17.2952", "4.0.17.2952", false},
		{"newer", "4.0.17.2952", "4.0.18.1", false},
		{"older patch", "4.0.17.2952", "4.0.17.2951", true},
		{"older minor", "v1.37.4", "v1.36.9", true},
		{"compared as numbers", "1.10.0", "1.9.0", true},
		{"older k0s respin", "v1.37.4+k0s.1", "v1.37.4+k0s.0", true},
		{"newer k0s respin", "v1.37.4+k0s.0", "v1.37.4+k0s.1", false},
		{"content tags have no order", "c-3055d6afce53b57b", "c-777be3e881e3d9d5", false},
		{"the s5n image has no tag", "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := olderVersion(c.old, c.now); got != c.want {
				t.Errorf("olderVersion(%q, %q) = %v, want %v", c.old, c.now, got, c.want)
			}
		})
	}
}

func TestOlderImages(t *testing.T) {
	app := func(repo, tag string) map[string]variant {
		return map[string]variant{"default": {Repository: repo, Tag: tag}}
	}
	old := map[string]map[string]variant{
		"sonarr": app("a/sonarr", "4.0.2"), "radarr": app("a/radarr", "5.1.0"),
		"flood": app("a/flood", "4.17.0"), "gone": app("a/gone", "1.0.0"),
	}
	now := map[string]map[string]variant{
		"sonarr": app("a/sonarr", "4.0.1"), "radarr": app("a/radarr", "5.2.0"),
		"flood": app("b/flood", "4.16.0"), "added": app("a/added", "0.1.0"),
	}
	want := []string{"sonarr 4.0.2 -> 4.0.1"}
	if got := olderImages(old, now); !slices.Equal(got, want) {
		t.Errorf("olderImages = %q, want %q", got, want)
	}
}

func TestOlderPins(t *testing.T) {
	old := map[string]string{
		"k0s": "v1.37.4+k0s.0", "k0sSHA256amd64": "9", "metallb": "0.15.3",
		"authelia": "docker.io/authelia/authelia:4.39.2@sha256:aa", "gone": "2.0.0",
	}
	now := map[string]string{
		"k0s": "v1.37.4+k0s.0", "k0sSHA256amd64": "1", "metallb": "0.15.4",
		"authelia": "docker.io/authelia/authelia:4.39.1@sha256:bb", "added": "1.0.0",
	}
	want := []string{"authelia 4.39.2 -> 4.39.1"}
	if got := olderPins(old, now); !slices.Equal(got, want) {
		t.Errorf("olderPins = %q, want %q", got, want)
	}
}
