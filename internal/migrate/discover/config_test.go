package discover

// config_test.go is discovery reading a real source host's config directories: real
// directories and real links, rather than a MapFS.

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

// sourceHost is a source install whose config directories are real directories under
// a temporary base: an Arr, qBittorrent, and the data root their two mounts share.
type sourceHost struct {
	base string // the whole fixture
	// sonarr and qbit are the two config directories a test plants a link in.
	sonarr string
	qbit   string
	f      *fixture
}

func realSource(t *testing.T) *sourceHost {
	t.Helper()
	base := t.TempDir()
	s := &sourceHost{
		base:   base,
		sonarr: filepath.Join(base, "apps", "sonarr"),
		qbit:   filepath.Join(base, "apps", "qbittorrent"),
		f:      newFixture(t),
	}
	downloads := filepath.Join(base, "data", "Downloads")
	for _, dir := range []string{s.sonarr, s.qbit, downloads, filepath.Join(base, "data", "media", "TV")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("make %s: %v", dir, err)
		}
	}
	s.f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: s.sonarr},
			{volume: "library", path: "/library", host: filepath.Join(base, "data", "media")},
		},
	})
	s.f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: s.qbit},
			{volume: "downloads", path: "/downloads", host: downloads},
		},
	})
	s.write(t, filepath.Join(s.sonarr, "config.xml"), "<Config><Port>8989</Port></Config>\n")
	s.write(t, filepath.Join(s.sonarr, "sonarr.db"), string(arrDB(t, "/library/TV")))
	s.write(t, filepath.Join(s.qbit, "qBittorrent", "qBittorrent.conf"),
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	return s
}

// write puts one file on the host.
func (s *sourceHost) write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("make %s: %v", filepath.Dir(name), err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// link plants a symbolic link at name, pointing at target.
func (s *sourceHost) link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatalf("link %s to %s: %v", name, target, err)
	}
}

// discover reads the source the way box does on a host: each app's config
// directory through a handle on it.
func (s *sourceHost) discover(t *testing.T) (*plan.Plan, Report, error) {
	t.Helper()
	return Discover(context.Background(), NewDirectory(s.f.manifests), Options{
		Config:  HostConfig{Root: "/"},
		TempDir: t.TempDir(),
	})
}

// noteFinds is whether the report carries want as one of its lines.
func noteFinds(rep Report, want string) bool {
	for _, note := range rep.Notes {
		if note == want {
			return true
		}
	}
	return false
}

func TestDiscoverDoesNotReadAConfigFileALinkLeadsTo(t *testing.T) {
	s := realSource(t)
	outside := filepath.Join(s.base, "cinema.xml")
	s.write(t, outside, "<Config><Port>9898</Port></Config>\n")
	if err := os.Remove(filepath.Join(s.sonarr, "config.xml")); err != nil {
		t.Fatalf("remove the config: %v", err)
	}
	s.link(t, outside, filepath.Join(s.sonarr, "config.xml"))

	p, rep, err := s.discover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got := p.Apps["sonarr"].Ports; !reflect.DeepEqual(got, []int{8989}) {
		t.Fatalf("sonarr's ports are %v: the port %s holds was read instead of the app's", got, outside)
	}
	want := "not read: " + filepath.Join(s.sonarr, "config.xml") + " leads outside " + s.sonarr
	if !noteFinds(rep, want) {
		t.Fatalf("the report does not say %q:\n%s", want, strings.Join(rep.Notes, "\n"))
	}
}

func TestDiscoverReadsAConfigLinkThatStaysInsideTheDirectory(t *testing.T) {
	s := realSource(t)
	s.write(t, filepath.Join(s.sonarr, "config-real.xml"), "<Config><Port>8991</Port></Config>\n")
	if err := os.Remove(filepath.Join(s.sonarr, "config.xml")); err != nil {
		t.Fatalf("remove the config: %v", err)
	}
	s.link(t, "config-real.xml", filepath.Join(s.sonarr, "config.xml"))

	p, rep, err := s.discover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got := p.Apps["sonarr"].Ports; !reflect.DeepEqual(got, []int{8991}) {
		t.Fatalf("sonarr's ports are %v, want the link's own target read", got)
	}
	for _, note := range rep.Notes {
		if strings.HasPrefix(note, "not read: ") {
			t.Fatalf("a link inside the app's own directory was reported as unreadable: %q", note)
		}
	}
}

func TestDiscoverDoesNotReadAFileUnderALinkThatLeavesTheDirectory(t *testing.T) {
	s := realSource(t)
	outside := filepath.Join(s.base, "cinema-qbittorrent")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatalf("make %s: %v", outside, err)
	}
	s.write(t, filepath.Join(outside, "qBittorrent.conf"), "[WebUI]\nPort=9090\n")
	if err := os.RemoveAll(filepath.Join(s.qbit, "qBittorrent")); err != nil {
		t.Fatalf("remove qBittorrent's own settings: %v", err)
	}
	s.link(t, outside, filepath.Join(s.qbit, "qBittorrent"))

	p, rep, err := s.discover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got := p.Apps["qbittorrent"].Ports; !reflect.DeepEqual(got, []int{8080}) {
		t.Fatalf("qbittorrent's ports are %v: the port %s holds was read instead of the app's", got, outside)
	}
	want := "not read: " + filepath.Join(s.qbit, "qBittorrent", "qBittorrent.conf") + " leads outside " + s.qbit
	if !noteFinds(rep, want) {
		t.Fatalf("the report does not say %q:\n%s", want, strings.Join(rep.Notes, "\n"))
	}
}

func TestDiscoverDoesNotCopyADatabaseALinkLeadsTo(t *testing.T) {
	s := realSource(t)
	outside := filepath.Join(s.base, "cinema.db")
	own := filepath.Join(s.sonarr, "sonarr.db")
	if err := os.Rename(own, outside); err != nil {
		t.Fatalf("move the database to %s: %v", outside, err)
	}
	s.link(t, outside, own)

	_, _, err := s.discover(t)
	if err == nil {
		t.Fatal("discovery read an Arr's root folders out of a database a link leads to")
	}
	for _, want := range []string{"sonarr's sonarr.db was not read", "leads outside", own} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
}

// asRootLink answers the link decision as if root had made the link at path: the test
// process is not root, so whose link it is is the test's own answer.
func asRootLink(t *testing.T, path, target string) {
	t.Helper()
	previous := linkTarget
	linkTarget = func(at string) (string, error) {
		if at == path {
			return target, nil
		}
		return previous(at)
	}
	t.Cleanup(func() { linkTarget = previous })
}

// linked tells the source's config directory for an app: the directory moves inside
// the base and a link is left at the name the source uses.
func (s *sourceHost) linked(t *testing.T, dir string) string {
	t.Helper()
	target := dir + "-library"
	if err := os.Rename(dir, target); err != nil {
		t.Fatalf("move %s to %s: %v", dir, target, err)
	}
	if err := os.Symlink(target, dir); err != nil {
		t.Fatalf("link %s to %s: %v", dir, target, err)
	}
	return target
}

func TestDiscoverFollowsAConfigDirectoryLinkRootMade(t *testing.T) {
	s := realSource(t)
	target := s.linked(t, s.sonarr)
	s.write(t, filepath.Join(target, "config.xml"), "<Config><Port>8987</Port></Config>\n")
	asRootLink(t, s.sonarr, target)

	p, rep, err := s.discover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got := p.Apps["sonarr"].Ports; !reflect.DeepEqual(got, []int{8987}) {
		t.Fatalf("sonarr's ports are %v, want the port %s holds", got, filepath.Join(target, "config.xml"))
	}
	for _, note := range rep.Notes {
		if strings.HasPrefix(note, "not read: ") {
			t.Fatalf("a read through the directory the link names was reported as unreadable: %q", note)
		}
	}
}

func TestDiscoverRefusesAConfigDirectoryLinkItCannotTrust(t *testing.T) {
	s := realSource(t)
	target := s.linked(t, s.sonarr)
	// A directory anyone can write is one the link could have been swapped in.
	if err := os.Chmod(filepath.Join(s.base, "apps"), 0o777); err != nil {
		t.Fatalf("chmod the apps directory: %v", err)
	}

	_, _, err := s.discover(t)
	if err == nil {
		t.Fatalf("discovery followed the link at %s, which is not root's alone", s.sonarr)
	}
	for _, want := range []string{
		s.sonarr,
		"is a link someone other than root could change",
		"point the source at " + target + " instead",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
}

func TestDiscoverStillReportsAFileALinkLeadsToInsideAFollowedDirectory(t *testing.T) {
	s := realSource(t)
	target := s.linked(t, s.sonarr)
	outside := filepath.Join(s.base, "cinema.xml")
	s.write(t, outside, "<Config><Port>9898</Port></Config>\n")
	if err := os.Remove(filepath.Join(target, "config.xml")); err != nil {
		t.Fatalf("remove the config: %v", err)
	}
	s.link(t, outside, filepath.Join(target, "config.xml"))
	asRootLink(t, s.sonarr, target)

	p, rep, err := s.discover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got := p.Apps["sonarr"].Ports; !reflect.DeepEqual(got, []int{8989}) {
		t.Fatalf("sonarr's ports are %v: the port %s holds was read instead of the app's", got, outside)
	}
	want := "not read: " + filepath.Join(s.sonarr, "config.xml") + " leads outside " + s.sonarr
	if !noteFinds(rep, want) {
		t.Fatalf("the report does not say %q:\n%s", want, strings.Join(rep.Notes, "\n"))
	}
}
