package setup

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

// The plain path report, byte for byte: the columns' names, then one row with the
// path, state, device, filesystem and free space in columns, and what is already
// there under it. It is what LinePrompt's Note gets.
func TestPathCheckTextIsUnchanged(t *testing.T) {
	check := PathCheck{
		Reports: []PathReport{
			{
				Kind:  "data",
				Path:  "/srv/s5n/data",
				Mount: Mount{Major: 8, Minor: 2, Point: "/srv", FSType: "btrfs", Source: "/dev/sdb1"},
				Free:  900 * 1024 * 1024 * 1024,
			},
			{
				Kind:    "config",
				Path:    "/srv/s5n/config",
				Exists:  true,
				Owner:   "1000:1000",
				Mount:   Mount{Major: 8, Minor: 2, Point: "/srv", FSType: "btrfs", Source: "/dev/sdb1"},
				Free:    900 * 1024 * 1024 * 1024,
				Summary: "empty",
			},
		},
	}
	// The table says where things live and what is on them; the directories beneath
	// the paths are the first start's business and are not a sentence to read.
	const want = `where things live
  kind    path             state   device     fs     free
  data    /srv/s5n/data    new     /dev/sdb1  btrfs  900.0 GiB free
  config  /srv/s5n/config  exists  /dev/sdb1  btrfs  900.0 GiB free
          empty`
	if got := check.Text(); got != want {
		t.Fatalf("the plain report changed:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

// LinePrompt does not implement PathChecker, so init hands it Note(check.Text())
// and its output stays what it was.
func TestLinePromptStaysOnTheTextPath(t *testing.T) {
	var p Prompter = &LinePrompt{}
	if _, ok := p.(PathChecker); ok {
		t.Fatal("LinePrompt now implements PathChecker: the line prompt's report would change")
	}
}

// The unattended path uses a zero-value prompt: the report still reaches Note, and
// that must be silent, not a nil dereference.
func TestZeroLinePromptNoteDoesNotPanic(t *testing.T) {
	if err := (&LinePrompt{}).Note("a report"); err != nil {
		t.Fatalf("Note: %v", err)
	}
}

// The device column names the disk: what the mount table calls it, the kernel's
// numbers when it has no source, and a word when there is no mount at all. Both
// renderers read it from here, so neither can print a number the other names.
func TestTheDeviceColumnNamesTheDisk(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mount Mount
		want  string
	}{
		{"a device node", Mount{Major: 253, Minor: 4, Point: "/var", FSType: "xfs", Source: "/dev/vda4"}, "/dev/vda4"},
		{"a btrfs subvolume", Mount{Major: 8, Minor: 2, Point: "/srv", FSType: "btrfs", Source: "/dev/sdb1[/@srv]"}, "/dev/sdb1"},
		{"a pseudo filesystem", Mount{Major: 0, Minor: 34, Point: "/", FSType: "overlay", Source: "overlay"}, "overlay"},
		{"a mount with no source", Mount{Major: 253, Minor: 4, Point: "/var", FSType: "xfs"}, "253:4"},
		{"no mount at all", Mount{}, "unknown"},
	} {
		if got := (PathReport{Mount: tc.mount}).Device(); got != tc.want {
			t.Fatalf("%s: device = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A path that was answered through a link is one cell of the same width in both
// renderers, arrow and all: the heading stays over its own column.
func TestTheArrowOfAResolvedPathLinesUp(t *testing.T) {
	report := PathReport{
		Kind:  "data",
		Path:  "/srv/s5n/data",
		Link:  "/srv/data",
		Mount: Mount{Major: 253, Minor: 4, Point: "/var", FSType: "xfs", Source: "/dev/vda4"},
		Free:  900 * 1024 * 1024 * 1024,
	}
	text := PathCheck{Reports: []PathReport{report}}.Text()
	if want := "/srv/data → /srv/s5n/data"; !strings.Contains(text, want) {
		t.Fatalf("the table does not show where the answer really is:\n%s", text)
	}
	heading, row := line(t, text, "kind"), line(t, text, "→")
	// The arrow is one column wide and three bytes long, so the two lines' columns are
	// compared in what a person sees.
	at := func(s, column string) int { return utf8.RuneCountInString(s[:strings.Index(s, column)]) }
	if got, want := at(row, "xfs"), at(heading, "fs"); got != want {
		t.Fatalf("the filesystem column starts at %d on the row and %d in the heading:\n%s", got, want, text)
	}
}

// The warning a terminal UI draws: a path on a separate mount that is the same
// device as /. Nothing may leak into the plain text.
func TestInspectMarksTheRootDevice(t *testing.T) {
	h := newFakeHost()
	h.mounts = []Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 1, Point: "/srv", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/mnt/disk", FSType: "btrfs"},
	}
	h.dirs["/srv"] = true
	h.dirs["/mnt/disk"] = true
	d := &Decision{Host: h}

	same, err := d.inspect("data", "/srv/s5n/data", 1000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if same.SameDevice != true || same.OnRoot != false {
		t.Fatalf("a path on /srv (8:1, like /) should share the root device: %+v", same)
	}
	other, err := d.inspect("data", "/mnt/disk/s5n/data", 1000, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if other.SameDevice || other.OnRoot {
		t.Fatalf("a path on another disk should be quiet: %+v", other)
	}
	got := (PathCheck{Reports: []PathReport{other}}).Text()
	if strings.Contains(got, "shares") || strings.Contains(got, "root filesystem") {
		t.Fatalf("the plain report grew a warning it did not have before:\n%s", got)
	}
}

// A missing path is refused at the question, not after the platform and the release
// exist: a filesystem mounted read-only has no directory box can make, and no chown
// fixes it.
func TestAMissingPathOnAReadOnlyFilesystemIsRefusedAtTheQuestion(t *testing.T) {
	h := newHarness(t)
	// A fresh host: /srv/s5n is there, read-only, and nothing below it exists.
	delete(h.host.dirs, "/srv/s5n/data")
	delete(h.host.dirs, "/srv/s5n/config")
	h.host.access["/srv/s5n"] = AccessReadOnly
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha"}}

	_, err := h.run(h.options())
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("init = %v, want a refusal saying the filesystem is read-only", err)
	}
	if len(h.host.mkdirs) != 0 {
		t.Fatalf("box made %v before refusing", h.host.mkdirs)
	}
	if events := strings.Join(h.prompt.events, ","); strings.Contains(events, "confirm:create") {
		t.Fatalf("the create question was asked for a path that cannot be made:\n%s", events)
	}
}

// The other refusal the create question needs: a missing path under a directory
// safefs.OpenOwned would not open, here one another user owns. The error is the
// safe-file rule's own, so the question and the write give one reason.
func TestAMissingPathUnderADirectoryBoxCannotAnchorOnIsRefusedAtTheQuestion(t *testing.T) {
	h := newHarness(t)
	delete(h.host.dirs, "/srv/s5n/data")
	delete(h.host.dirs, "/srv/s5n/config")
	h.host.unowned["/srv/s5n"] = errors.New("/srv/s5n is owned by uid 4310, and box works only in a root it can trust: one the seedbox's user 1000 or root owns")
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha"}}

	_, err := h.run(h.options())
	if err == nil || !strings.Contains(err.Error(), "box cannot make /srv/s5n/data") || !strings.Contains(err.Error(), "owned by uid 4310") {
		t.Fatalf("init = %v, want a refusal naming the path and the directory box cannot use", err)
	}
	if len(h.host.mkdirs) != 0 {
		t.Fatalf("box made %v before refusing", h.host.mkdirs)
	}
}

// The report carries the default tree box offered and the reason it chose its
// filesystem, without changing the table's columns.
func TestPathCheckPrintsTheDefaultTreeAndWhy(t *testing.T) {
	check := PathCheck{
		Reports: []PathReport{{
			Kind:  "data",
			Path:  "/home/s5n/alice/data",
			Mount: Mount{Major: 8, Minor: 2, Point: "/home", FSType: "ext4", Source: "/dev/sdb1"},
			Free:  900 * 1024 * 1024 * 1024,
		}},
		Default:    "/home/s5n/alice",
		DefaultWhy: "/home is its own filesystem and holds alice's home",
	}
	text := check.Text()
	for _, want := range []string{
		"/home/s5n/alice/data",
		"default /home/s5n/alice: /home is its own filesystem and holds alice's home",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the path report does not show %q:\n%s", want, text)
		}
	}
}
