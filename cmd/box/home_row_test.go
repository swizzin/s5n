package main

import (
	"github.com/swizzin/s5n/internal/seedbox"
	"testing"
)

func TestSettingsUnreadableInOwnerHomeShowsTheChownCommand(t *testing.T) {
	folder := "/home/alice/.config/box"
	res := seedbox.MoveResult{Reason: seedbox.ReasonSettingsUnreadable, UID: 4310, GID: 4311, Folder: folder, FolderInHome: true}
	row, ok := reasonRow(res)
	if !ok {
		t.Fatal("no row for unreadable old settings")
	}
	want := "sudo chown -R 4310:4311 " + folder
	if row.Command != want {
		t.Fatalf("row command = %q, want %q", row.Command, want)
	}
	res.FolderInHome = false
	row, ok = reasonRow(res)
	if !ok || row.Command != "" {
		t.Fatalf("row for a folder outside the home = %+v, %v, want no command", row, ok)
	}
}
