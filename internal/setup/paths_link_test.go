package setup

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/say"
)

// ---- a host whose /srv is a link --------------------------------------------

// ucoreHarness is a host like Fedora CoreOS: / is an overlay, and /srv is a relative
// link to var/srv, which is on /var's own filesystem. Neither path is there yet.
func ucoreHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.host.dirs = map[string]bool{"/": true, "/var": true, "/var/srv": true}
	h.host.links = map[string]string{"/srv": "var/srv"}
	h.host.mounts = []Mount{
		{Major: 0, Minor: 34, Point: "/", FSType: "overlay", Source: "overlay"},
		{Major: 253, Minor: 4, Point: "/var", FSType: "xfs", Source: "/dev/vda4"},
	}
	return h
}

// line is the report line that carries want, for the assertions that read one row.
func line(t *testing.T, text, want string) string {
	t.Helper()
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, want) {
			return l
		}
	}
	t.Fatalf("the report has no line with %q:\n%s", want, text)
	return ""
}

// A path given through a link is resolved when it is answered: the create question
// names the directory box will really make, the grant stores it, and the table says
// both names and the filesystem the resolved one is on.
func TestAPathGivenThroughALinkIsResolved(t *testing.T) {
	h := ucoreHarness(t)
	h.prompt.inputs = []string{"box.example.com", "/srv/data", "/srv/config"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if got, want := lookup(grantMap(t, h), "storage.data.path"), "/var/srv/data"; got != want {
		t.Fatalf("storage.data.path = %v, want the path it really names %q:\n%s", got, want, h.read(h.grantPath))
	}
	if got, want := lookup(grantMap(t, h), "storage.config.path"), "/var/srv/config"; got != want {
		t.Fatalf("storage.config.path = %v, want %q:\n%s", got, want, h.read(h.grantPath))
	}
	// Nothing reaches the create step as it was written: the link is behind it.
	if !contains(h.host.mkdirs, "/var/srv/data") || !contains(h.host.mkdirs, "/var/srv/config") {
		t.Fatalf("box made %v, want the resolved roots", h.host.mkdirs)
	}
	for _, made := range h.host.mkdirs {
		if strings.HasPrefix(made, "/srv/") {
			t.Fatalf("box made %s, which is a name through a link", made)
		}
	}
	// The question is asked about the path the directory lands at.
	if got := strings.Join(h.prompt.events, "\n"); !strings.Contains(got, "confirm:create /var/srv/data on that filesystem?") {
		t.Fatalf("the create question does not name the resolved path:\n%s", got)
	}
	// The table shows where the answer really is, and measures that filesystem.
	note := strings.Join(h.prompt.notes, "\n")
	if !strings.Contains(note, "/srv/data → /var/srv/data") {
		t.Fatalf("the table does not show the resolved data path:\n%s", note)
	}
	if !strings.Contains(note, "/srv/config → /var/srv/config") {
		t.Fatalf("the table does not show the resolved config path:\n%s", note)
	}
	data := line(t, note, "→ /var/srv/data")
	if !strings.Contains(data, "xfs") || strings.Contains(data, "overlay") {
		t.Fatalf("the data row measures the wrong filesystem:\n%s", note)
	}
	if strings.Contains(note, "root filesystem") {
		t.Fatalf("a path on /var is reported as growing the system disk:\n%s", note)
	}
}

// A path that is there, given through a link, is read where it really is: the account
// that owns the files is the target's, and the grant keeps the resolved name.
func TestAnExistingPathThroughALinkIsReadAtItsTarget(t *testing.T) {
	h := ucoreHarness(t)
	h.host.dirs["/var/srv/data"] = true
	h.host.dirs["/var/srv/config"] = true
	h.host.owners["/var/srv/data"] = owner{1500, 1600}
	h.host.listing["/var/srv/data"] = []DirEntry{{Name: "downloads", IsDir: true}}
	opts := h.unattended()
	opts.DataPath = "/srv/data"
	opts.ConfigPath = "/srv/config"
	opts.Apps = []string{"alpha"}
	opts.PUID, opts.PGID = 1000, 1000

	if _, err := h.run(opts); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if got, want := grantID(t, h, "global.puid"), 1500; got != want {
		t.Fatalf("puid = %d, want the target's owner %d", got, want)
	}
	if got, want := lookup(grantMap(t, h), "storage.data.path"), "/var/srv/data"; got != want {
		t.Fatalf("storage.data.path = %v, want %q", got, want)
	}
	if note := strings.Join(h.prompt.notes, "\n"); !strings.Contains(note, "/srv/data → /var/srv/data") {
		t.Fatalf("the table does not show the resolved path:\n%s", note)
	}
}

// A link to nothing is refused where it is answered, naming both, before a file is
// written or a cluster is reached.
func TestAPathThroughALinkToNothingIsRefused(t *testing.T) {
	h := ucoreHarness(t)
	h.host.links["/srv"] = "var/nowhere"
	h.prompt.inputs = []string{"box.example.com", "/srv/data", "/srv/config"}
	h.prompt.multis = [][]string{{"alpha"}}

	_, err := h.run(h.options())
	if err == nil {
		t.Fatalf("a data path through a link to nothing was accepted:\n%s", h.out)
	}
	for _, want := range []string{"/srv", "var/nowhere", "not there"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
	if h.exists(h.grantPath) {
		t.Fatalf("the refusal wrote the grant:\n%s", h.read(h.grantPath))
	}
	if len(h.applied) != 0 {
		t.Fatal("the refusal reached apply")
	}
}

// A link that resolves into a place box refuses anyway is refused with both names: a
// path that is a link to the filesystem's root is not a directory box keeps a root in.
func TestAPathThatIsALinkToTheRootIsRefused(t *testing.T) {
	h := newHarness(t)
	h.host.dirs["/srv"] = true
	h.host.links["/srv/data"] = "/"
	opts := h.unattended()
	opts.DataPath = "/srv/data"
	opts.Apps = []string{"alpha"}

	_, err := h.run(opts)
	if err == nil {
		t.Fatalf("a data path that is a link to / was accepted:\n%s", h.out)
	}
	for _, want := range []string{"/srv/data", "link to /"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
}

// A granted mount is a host directory like the two roots: given through a link, the
// grant keeps the directory it really names and the table shows both.
func TestAMountGivenThroughALinkIsResolved(t *testing.T) {
	h := ucoreHarness(t)
	h.host.dirs["/var/srv/data"] = true
	h.host.dirs["/var/srv/config"] = true
	h.host.dirs["/var/srv/library"] = true
	opts := h.unattended()
	opts.DataPath = "/srv/data"
	opts.ConfigPath = "/srv/config"
	opts.Apps = []string{"alpha"}
	opts.Mounts = map[string]string{"library": "/srv/library"}
	opts.MountsSet = true

	if _, err := h.run(opts); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if got, want := lookup(grantMap(t, h), "storage.mounts.library.path"), "/var/srv/library"; got != want {
		t.Fatalf("storage.mounts.library.path = %v, want %q:\n%s", got, want, h.read(h.grantPath))
	}
	if note := strings.Join(h.prompt.notes, "\n"); !strings.Contains(note, "/srv/library → /var/srv/library") {
		t.Fatalf("the table does not show the resolved mount:\n%s", note)
	}
}

// A path inside a test node is not the host's: box cannot see the node's filesystem, so
// it stores the answer as given rather than resolving it against links the node may not
// have.
func TestAPathInsideANodeIsStoredAsGiven(t *testing.T) {
	h := ucoreHarness(t)
	opts := h.unattended()
	opts.PathsInNode = true
	opts.DataPath = "/srv/data"
	opts.ConfigPath = "/srv/config"
	opts.Apps = []string{"alpha"}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if got, want := lookup(grantMap(t, h), "storage.data.path"), "/srv/data"; got != want {
		t.Fatalf("storage.data.path = %v, want the node's own name %q", got, want)
	}
	if len(h.host.mkdirs) != 0 {
		t.Fatalf("box made %v inside a host it cannot see", h.host.mkdirs)
	}
}

// The overlap check runs on the resolved paths: a granted directory that is a link into
// the data root is inside it, whatever its own name says.
func TestAMountThatResolvesIntoTheDataRootIsRefused(t *testing.T) {
	h := newFakeHost()
	h.dirs["/srv"] = true
	h.dirs["/srv/data"] = true
	h.dirs["/srv/data/inside"] = true
	h.dirs["/srv/config"] = true
	h.links["/srv/library"] = "/srv/data/inside"
	d := &Decision{Host: h}
	opts := Options{Mounts: map[string]string{"library": "/srv/library"}, MountsSet: true}

	_, _, err := d.decideMounts(opts, nil, "/srv/data", "/srv/config", 1000, 1000, false)
	if err == nil {
		t.Fatal("a mount that is a link into the data root was accepted")
	}
	for _, want := range []string{"overlaps", "/srv/data/inside"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
}

// ---- the rule itself --------------------------------------------------------

// Resolve follows the links in the part of a path that is there and re-appends the
// rest, on a real tree: the installer's answer is the kernel's own, not a guess.
func TestResolveFollowsEveryLink(t *testing.T) {
	base := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(base, "real", "srv"), 0o755))
	must(os.Symlink("real", filepath.Join(base, "link")))
	must(os.Symlink(filepath.Join(base, "link"), filepath.Join(base, "again")))
	must(os.Symlink("nowhere", filepath.Join(base, "dangling")))
	must(os.Symlink(filepath.Join(base, "loop-b"), filepath.Join(base, "loop-a")))
	must(os.Symlink(filepath.Join(base, "loop-a"), filepath.Join(base, "loop-b")))
	must(os.Symlink("/", filepath.Join(base, "root")))

	host := LinuxPathHost{}
	for _, tc := range []struct{ given, want string }{
		// A link above the tail that is not there yet.
		{filepath.Join(base, "link", "srv", "data"), filepath.Join(base, "real", "srv", "data")},
		// A link to a link.
		{filepath.Join(base, "again", "srv"), filepath.Join(base, "real", "srv")},
		// A path with no link is itself.
		{filepath.Join(base, "real", "srv"), filepath.Join(base, "real", "srv")},
		// The root is the root.
		{"/", "/"},
	} {
		got, err := host.Resolve(tc.given)
		if err != nil {
			t.Fatalf("Resolve(%s): %v", tc.given, err)
		}
		if got != tc.want {
			t.Fatalf("Resolve(%s) = %s, want %s", tc.given, got, tc.want)
		}
	}
	// A link to the root resolves to it: what box refuses about / is the caller's.
	if got, err := host.Resolve(filepath.Join(base, "root")); err != nil || got != "/" {
		t.Fatalf("Resolve(link to /) = %q, %v, want /", got, err)
	}
	// A link to nothing, and a link that leads back to itself, are refusals naming the
	// name that is wrong.
	if _, err := host.Resolve(filepath.Join(base, "dangling", "data")); err == nil ||
		!strings.Contains(err.Error(), "not there") {
		t.Fatalf("a dangling link was resolved: %v", err)
	}
	if _, err := host.Resolve(filepath.Join(base, "loop-a", "data")); err == nil ||
		!strings.Contains(err.Error(), "lead back") {
		t.Fatalf("a loop was resolved: %v", err)
	}
}

// A symlink that is read by a flow is still never read through: the frozen path of an
// install that predates its resolution keeps the ids the operator gave.
func TestTheOwnerBeyondALinkIsNeverRead(t *testing.T) {
	h := newFakeHost()
	h.links["/srv/data"] = "/srv/elsewhere"
	h.dirs["/srv/elsewhere"] = true
	h.owners["/srv/elsewhere"] = owner{1500, 1600}
	h.listing["/srv/elsewhere"] = []DirEntry{{Name: "downloads", IsDir: true}}
	var out bytes.Buffer
	d := &Decision{Host: h, Say: &say.Plain{W: &out}}

	uid, gid, holds, err := d.dataOwner("/srv/data")
	if err != nil {
		t.Fatal(err)
	}
	if holds || uid != 0 || gid != 0 {
		t.Fatalf("the link's target was read: %d:%d, holds %v", uid, gid, holds)
	}
	if want := "box does not follow it"; !strings.Contains(out.String(), want) {
		t.Fatalf("the link is not said out loud:\n%s", out.String())
	}
}
