package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func repoManagers(t *testing.T) []manager {
	t.Helper()
	config, err := os.ReadFile(filepath.Join("..", "..", renovateFile))
	if err != nil {
		t.Fatal(err)
	}
	managers, err := parseManagers(config)
	if err != nil {
		t.Fatal(err)
	}
	return managers
}

func bumpFile(t *testing.T, path string, b []byte) []byte {
	t.Helper()
	for _, m := range repoManagers(t) {
		if !m.manages(path) {
			continue
		}
		out, n, err := m.bump(b)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			t.Fatalf("no pin matched in %s", path)
		}
		return out
	}
	t.Fatalf("no manager covers %s", path)
	return nil
}

func TestBumpVariantsIsAReleasableBump(t *testing.T) {
	old, err := os.ReadFile(filepath.Join("..", "..", variantsFile))
	if err != nil {
		t.Fatal(err)
	}
	bumped := bumpFile(t, variantsFile, old)
	oldApps, err := parseVariants(old)
	if err != nil {
		t.Fatal(err)
	}
	newApps, err := parseVariants(bumped)
	if err != nil {
		t.Fatal(err)
	}
	moved, refused := variantReason(oldApps, newApps)
	if refused != "" {
		t.Fatalf("decide refuses the rehearsed bump: %s", refused)
	}
	pinned := 0
	for app, byName := range oldApps {
		for name, v := range byName {
			if v.Digest == "" {
				continue
			}
			pinned++
			n := newApps[app][name]
			if n.Digest == v.Digest {
				t.Errorf("%s/%s: the digest did not move", app, name)
			}
			if b := classify(v.Tag, n.Tag); numericParts(v.Tag) != nil && b != bumpPatch && b != bumpMinor {
				t.Errorf("%s/%s: %s -> %s is not a patch or minor", app, name, v.Tag, n.Tag)
			}
		}
	}
	if moved != pinned || pinned == 0 {
		t.Errorf("%d of %d pinned images moved", moved, pinned)
	}
	if bytes.Count(bumped, []byte("\n")) != bytes.Count(old, []byte("\n")) ||
		bytes.Count(bumped, []byte("#")) != bytes.Count(old, []byte("#")) {
		t.Error("the bump changed the file's lines or comments, not only its pins")
	}
}

func TestBumpRaisesPlatformPins(t *testing.T) {
	old := "\nauthelia: \"docker.io/authelia/authelia:4.39.28@" + hex64("d") + "\"  # renovate: datasource=docker depName=authelia/authelia\n" +
		"k0s: v1.37.4+k0s.0       # renovate: datasource=github-releases depName=k0sproject/k0s\n" +
		"k0sSHA256amd64: \"db36\"\n"
	got := string(bumpFile(t, platformFile, []byte(old)))
	for _, want := range []string{"authelia:4.40.29@sha256:", "k0s: v1.38.5+k0s.0 ", "k0sSHA256amd64: \"db36\"\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, hex64("d")) {
		t.Error("the digest did not move")
	}
}

func TestRaise(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"4.1.4", "4.2.5"},
		{"v0.17.0", "v0.18.1"},
		{"12.4", "12.5"},
		{"1.43.6.11212", "1.44.7.11213"},
		{"5.3.1-lt2.1-10g", "5.4.2-lt2.1-10g"},
		{"3", "3"},
		{"alpine-slim", "alpine-slim"},
	} {
		got, err := raise(c.in)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.in, got, c.want)
		}
	}
}
