package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/selfupdate"
)

func runRollbackBox(t *testing.T, b *boxUpdate) error {
	t.Helper()
	return updateRun{Box: b, Charts: func(context.Context) error {
		t.Error("rollback ran chart work")
		return nil
	}}.run(context.Background())
}

func TestRollbackBoxMovesBackOnlyForAnOldKeptBox(t *testing.T) {
	cases := []struct {
		name      string
		version   string
		wantMoved bool
	}{
		{"0.9.19", "0.9.19", true},
		{"0.10.0", "0.10.0", false},
		{"0.11.0", "0.11.0", false},
		{"a dev build", "0.11.0-dev.abc123", false},
		{"not a version", "dev", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			setEuid(t, 0)
			out, transcript := plainOutput()
			dir := t.TempDir()
			boxPath := filepath.Join(dir, "box")
			writePrevious(t, boxPath, c.version)
			oldVals := filepath.Join(dir, "old-values.yaml")
			if err := os.WriteFile(oldVals, []byte("global: {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var moved, rolled bool
			moveSeedboxBack = func(unit func(grant, values string) error) (seedbox.MoveResult, error) {
				moved = true
				return seedbox.MoveResult{Moved: true, Files: seedbox.Files{Grant: filepath.Join(dir, "root.yaml"), Values: oldVals}}, nil
			}
			b := &boxUpdate{
				Options:     selfupdate.Options{},
				RollbackBox: true,
				Out:         out,
				Update:      noUpdate(t),
				Check:       noCheck(t),
				Executable:  func(selfupdate.Options) (string, error) { return boxPath, nil },
				Rollback:    func(string) error { rolled = true; return nil },
			}
			t.Cleanup(func() { moveSeedboxBack = seedbox.MoveBack })
			if err := runRollbackBox(t, b); err != nil {
				t.Fatal(err)
			}
			if moved != c.wantMoved {
				t.Fatalf("MoveBack called = %v, want %v", moved, c.wantMoved)
			}
			if !rolled {
				t.Fatal("binary was not put back")
			}
			if c.wantMoved && !strings.Contains(transcript.String(), "moved back to "+oldVals) {
				t.Fatalf("transcript lacks moved-back row:\n%s", transcript.String())
			}
		})
	}
}

func TestRollbackBoxNamesTheSetAsideSettingsFile(t *testing.T) {
	setEuid(t, 0)
	out, transcript := plainOutput()
	dir := t.TempDir()
	boxPath := filepath.Join(dir, "box")
	writePrevious(t, boxPath, "0.9.19")
	oldVals := filepath.Join(dir, "old-values.yaml")
	moveSeedboxBack = func(func(string, string) error) (seedbox.MoveResult, error) {
		return seedbox.MoveResult{
			Moved:    true,
			Files:    seedbox.Files{Grant: filepath.Join(dir, "root.yaml"), Values: oldVals},
			SetAside: oldVals + ".ignored",
		}, nil
	}
	t.Cleanup(func() { moveSeedboxBack = seedbox.MoveBack })
	b := &boxUpdate{
		Options:     selfupdate.Options{},
		RollbackBox: true,
		Out:         out,
		Update:      noUpdate(t),
		Check:       noCheck(t),
		Executable:  func(selfupdate.Options) (string, error) { return boxPath, nil },
		Rollback:    func(string) error { return nil },
	}
	if err := runRollbackBox(t, b); err != nil {
		t.Fatal(err)
	}
	got := transcript.String()
	if !strings.Contains(got, oldVals+" was ignored") || !strings.Contains(got, "renamed to old-values.yaml.ignored") {
		t.Fatalf("transcript lacks set-aside row:\n%s", got)
	}
}

func TestRollbackBoxRefusesMissingKeptBoxBeforeMovingFiles(t *testing.T) {
	setEuid(t, 0)
	out, _ := plainOutput()
	dir := t.TempDir()
	boxPath := filepath.Join(dir, "box")
	moveSeedboxBack = func(func(string, string) error) (seedbox.MoveResult, error) {
		t.Error("MoveBack ran with no kept box")
		return seedbox.MoveResult{}, nil
	}
	t.Cleanup(func() { moveSeedboxBack = seedbox.MoveBack })
	called := false
	b := &boxUpdate{
		Options:     selfupdate.Options{},
		RollbackBox: true,
		Out:         out,
		Executable:  func(selfupdate.Options) (string, error) { return boxPath, nil },
		Rollback:    func(string) error { called = true; return nil },
	}
	err := runRollbackBox(t, b)
	if err == nil || !strings.Contains(err.Error(), "no box.previous") {
		t.Fatalf("err = %v, want missing previous refusal", err)
	}
	if called {
		t.Fatal("rollback ran with no kept box")
	}
}

func TestRollbackBoxHangsAsksVersionWithTimeout(t *testing.T) {
	setEuid(t, 0)
	out, transcript := plainOutput()
	dir := t.TempDir()
	boxPath := filepath.Join(dir, "box")
	prev := boxPath + ".previous"
	if err := os.WriteFile(prev, []byte("#!/bin/sh\nexec sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	oldTimeout := rollbackVersionTimeout
	rollbackVersionTimeout = 100 * time.Millisecond
	t.Cleanup(func() { rollbackVersionTimeout = oldTimeout })
	moved := false
	rolled := false
	moveSeedboxBack = func(func(string, string) error) (seedbox.MoveResult, error) {
		moved = true
		return seedbox.MoveResult{}, nil
	}
	t.Cleanup(func() { moveSeedboxBack = seedbox.MoveBack })
	b := &boxUpdate{
		Options:     selfupdate.Options{},
		RollbackBox: true,
		Out:         out,
		Executable:  func(selfupdate.Options) (string, error) { return boxPath, nil },
		Rollback:    func(string) error { rolled = true; return nil },
	}
	if err := runRollbackBox(t, b); err != nil {
		t.Fatal(err)
	}
	if !moved || !rolled {
		t.Fatalf("moved %v rolled %v, want both", moved, rolled)
	}
	if !strings.Contains(transcript.String(), "reverted to the previous version") {
		t.Fatalf("transcript = %q", transcript.String())
	}
}

func TestRollbackBoxFailedMoveBackLeavesTheBinary(t *testing.T) {
	setEuid(t, 0)
	out, _ := plainOutput()
	dir := t.TempDir()
	boxPath := filepath.Join(dir, "box")
	writePrevious(t, boxPath, "0.9.19")
	moveSeedboxBack = func(func(string, string) error) (seedbox.MoveResult, error) {
		return seedbox.MoveResult{}, errors.New("move back failed")
	}
	t.Cleanup(func() { moveSeedboxBack = seedbox.MoveBack })
	rolled := false
	b := &boxUpdate{
		Options:     selfupdate.Options{},
		RollbackBox: true,
		Out:         out,
		Executable:  func(selfupdate.Options) (string, error) { return boxPath, nil },
		Rollback:    func(string) error { rolled = true; return nil },
	}
	err := runRollbackBox(t, b)
	if err == nil || !strings.Contains(err.Error(), "move back failed") {
		t.Fatalf("err = %v", err)
	}
	if rolled {
		t.Fatal("binary was rolled back after MoveBack failed")
	}
}
