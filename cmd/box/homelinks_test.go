package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/seedbox"
)

func TestHomeLinksLeaveWhatIsThere(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	vols := []seedbox.Volume{
		{Kind: "data", Path: "/srv/s5n/alice/data"},
		{Kind: "config", Path: "/srv/s5n/alice/config"},
		{Kind: "mount-disk2", Mount: "disk2", Path: "/mnt/disk2"},
	}
	rows := homeLinkRows(home, os.Geteuid(), os.Getegid(), vols)
	if len(rows) != 2 || !strings.Contains(rows[0].Facts[0], "already exists") || rows[1].Facts[0] != "links to /srv/s5n/alice/config" {
		t.Errorf("rows = %+v", rows)
	}
	if got, _ := os.Readlink(filepath.Join(home, "config")); got != "/srv/s5n/alice/config" {
		t.Errorf("~/config links to %q", got)
	}
	if rows := homeLinkRows(home, os.Geteuid(), os.Getegid(), vols[1:]); len(rows) != 0 {
		t.Errorf("a second run says %+v", rows)
	}
}

func TestHomeLinksSkipASeedboxAtTheLinksOwnPath(t *testing.T) {
	home := t.TempDir()
	vols := []seedbox.Volume{
		{Kind: "data", Path: filepath.Join(home, "data")},
		{Kind: "config", Path: filepath.Join(home, "config", "s5n")},
	}
	if rows := homeLinkRows(home, os.Geteuid(), os.Getegid(), vols); len(rows) != 0 {
		t.Errorf("rows = %+v", rows)
	}
	if left, _ := os.ReadDir(home); len(left) != 0 {
		t.Errorf("box wrote %v", left)
	}
}
