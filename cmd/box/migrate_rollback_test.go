package main

import (
	"flag"
	"testing"
)

func TestMigrateApplyFlagSetHasRollback(t *testing.T) {
	fs := flag.NewFlagSet("migrate apply", flag.ContinueOnError)
	o := addMigrateApplyFlags(fs)
	if o.rollback == nil {
		t.Fatal("migrate apply has no --rollback flag")
	}
	if err := fs.Parse([]string{"--rollback", "snapshot.tar.gz"}); err != nil {
		t.Fatalf("parse --rollback: %v", err)
	}
	if !*o.rollback {
		t.Error("--rollback parsed false")
	}
	if got := fs.Arg(0); got != "snapshot.tar.gz" {
		t.Errorf("snapshot argument = %q", got)
	}
}
