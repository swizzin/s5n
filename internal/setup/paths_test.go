package setup

import (
	"strings"
	"testing"
)

// The plain path report, byte for byte: path, state, device, filesystem and free
// space in columns, what is already there under the row. It is what LinePrompt's
// Note gets.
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
  data    /srv/s5n/data    new     8:2     btrfs  900.0 GiB free
  config  /srv/s5n/config  exists  8:2     btrfs  900.0 GiB free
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
