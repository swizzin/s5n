package main

// migrate_copying_test.go: what a read says while its snapshot is written. Copying
// a config is the long part of a cutover, so each app is one line, in the order the
// snapshot holds them, between the last question and the digest.

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestACutoverSaysWhatItIsCopying is one line per app, in app order, each finished
// before the next starts, and the archive's close after them: all of it before the
// digest that ends the read.
func TestACutoverSaysWhatItIsCopying(t *testing.T) {
	manifests, root := discoverySource(t)
	out := filepath.Join(t.TempDir(), "final.tar.gz")
	o := cutoverOptionsFor(t, manifests)
	o.Root, o.Out, o.Replace, o.NoPriorDiscover = root, out, true, true
	reporter, text := recording()

	if err := cutover(context.Background(), o, reporter, proofOf()); !errors.Is(err, errCutoverStopped) {
		t.Fatalf("cutover = %v, want the replace path's stop\n%s", err, text)
	}
	screen := text.String()
	digest := strings.Index(screen, "box migrate cutover · final from")
	if digest < 0 {
		t.Fatalf("the cutover printed no digest:\n%s", screen)
	}
	at := 0
	for _, name := range []string{"qbittorrent", "sonarr"} {
		start := strings.Index(screen[at:digest], "copying "+name+"\n")
		if start < 0 {
			t.Fatalf("no line says it is copying %s, and the snapshot holds it:\n%s", name, screen)
		}
		start += at
		finished := regexp.MustCompile(`(?m)^✓ ` + name + ` +copied · `)
		loc := finished.FindStringIndex(screen[start:digest])
		if loc == nil {
			t.Fatalf("%s is never reported copied before the digest:\n%s", name, screen)
		}
		at = start + loc[1]
	}
	// The archive is synced and renamed after the last config: it is a step of
	// its own, and it is over before the digest.
	seal := strings.Index(screen[at:digest], "writing the snapshot\n")
	if seal < 0 {
		t.Fatalf("the run does not say it is writing the snapshot after the configs:\n%s", screen)
	}
	if !regexp.MustCompile(`(?m)^✓ snapshot +written · `).MatchString(screen[at:digest]) {
		t.Fatalf("the snapshot's close is never reported finished:\n%s", screen)
	}
}

// TestASurveyShowsNoCopying: a survey holds no configs, so it copies nothing and
// says nothing about copying.
func TestASurveyShowsNoCopying(t *testing.T) {
	manifests, root := discoverySource(t)
	out := filepath.Join(t.TempDir(), "source.tar.gz")
	o := readOf(t)
	o.Out, o.FromDir, o.Root = out, manifests, root
	reporter, screen := screenReporter(t)

	if _, err := migrateDiscover(context.Background(), o, reporter); err != nil {
		t.Fatalf("discover: %v\n%s", err, screen())
	}
	for _, line := range []string{"copying ", "writing the snapshot"} {
		if strings.Contains(screen(), line) {
			t.Errorf("a survey says %q, and it copies no configs:\n%s", line, screen())
		}
	}
}

// TestARehearsalSaysWhatItIsCopying: the other read that carries configs says the
// same, in the same place.
func TestARehearsalSaysWhatItIsCopying(t *testing.T) {
	manifests, root := discoverySource(t)
	out := filepath.Join(t.TempDir(), "source.tar.gz")
	o := readOf(t)
	o.Out, o.FromDir, o.Root, o.Rehearsal = out, manifests, root, true
	reporter, screen := screenReporter(t)

	if _, err := migrateDiscover(context.Background(), o, reporter); err != nil {
		t.Fatalf("discover --rehearsal: %v\n%s", err, screen())
	}
	screenText := screen()
	digest := strings.Index(screenText, "box migrate discover · rehearsal from")
	if digest < 0 {
		t.Fatalf("the rehearsal printed no digest:\n%s", screenText)
	}
	at := 0
	for _, name := range []string{"qbittorrent", "sonarr"} {
		start := strings.Index(screenText[at:digest], "copying "+name+"\n")
		if start < 0 {
			t.Fatalf("no line says it is copying %s, and a rehearsal carries it:\n%s", name, screenText)
		}
		at += start
	}
}
