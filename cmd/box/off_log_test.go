package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/snapshot"
	"github.com/swizzin/s5n/internal/update"
)

type runLogsFake struct{ now, before string }

func (r runLogsFake) Logs(_ context.Context, _ string, o update.LogOptions) (io.ReadCloser, error) {
	text := r.now
	if o.Previous {
		text = r.before
	}
	if text == "" && o.Previous {
		return nil, errors.New("it has not restarted")
	}
	return io.NopCloser(strings.NewReader(text)), nil
}

func TestTheLastLogLinesAreSafeToPrint(t *testing.T) {
	var many strings.Builder
	for i := range 30 {
		fmt.Fprintf(&many, "line %d\n", i)
	}
	for _, c := range []struct {
		name string
		logs runLogsFake
		want []string
	}{
		{"this run", runLogsFake{now: "a\n\n\x1b[31mboom\x1b[0m\a\n", before: "old"}, []string{"a", "[31mboom[0m"}},
		{"the run before", runLogsFake{now: "\n", before: "old\n"}, []string{"old"}},
		{"none", runLogsFake{}, nil},
	} {
		if got := lastLines(t.Context(), c.logs, "navidrome"); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := lastLines(t.Context(), runLogsFake{now: many.String()}, "x"); len(got) != offLogLines || got[offLogLines-1] != "line 29" {
		t.Errorf("a long log gave %q", got)
	}
	huge := runLogsFake{now: "starting\n" + strings.Repeat("x", 2<<20) + "\nFATAL: database is locked"}
	if got := lastLines(t.Context(), huge, "x"); len(got) != 3 || got[2] != "FATAL: database is locked" {
		t.Errorf("a huge line hides the error after it: %d lines", len(got))
	}
	if got := offLine(strings.Repeat("é", offLogWidth+5)); len([]rune(got)) != offLogWidth+1 {
		t.Errorf("a long line kept %d characters", len([]rune(got)))
	}
}

func TestAnAppThatCannotStartLeavesItsLog(t *testing.T) {
	var out bytes.Buffer
	run := startRun{on: []string{"navidrome", "plex", "sonarr", "tautulli"}, bad: []string{"plex"}}
	steps := run.steps(t, &out)
	var read []string
	steps.log = func(_ context.Context, name string) []string {
		read = append(read, name)
		return []string{"database disk image is malformed"}
	}
	if _, err := steps.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(read, []string{"plex"}) {
		t.Errorf("read the logs of %v, want plex's", read)
	}
	if strings.Count(out.String(), "database disk image is malformed") != 2 || !strings.Contains(out.String(), "its last log lines are below") {
		t.Errorf("the screen doesn't show the log when it happens and at the end:\n%s", out.String())
	}
	if len(run.kept) != 2 || run.kept[0].Name != "plex" || len(run.kept[0].Log) != 1 || run.kept[0].Command != "sudo box install plex" ||
		run.kept[1].Fact != "it needs plex, which couldn't start" {
		t.Errorf("kept %+v", run.kept)
	}
}

func TestStatusListsAnAppBoxTurnedOff(t *testing.T) {
	f := statusTest()
	was := statusCode(f)
	f.Off = []snapshot.Off{
		{Name: "navidrome", Fact: "couldn't start: it crashed 4 times", Command: "sudo box install navidrome", Log: []string{"boom"}},
		{Name: "tautulli", Fact: "it needs plex, which couldn't start", Command: "sudo box install tautulli"},
		{Name: f.Apps[0].Name, Fact: "stale"},
	}
	screen := statusScreenText(f)
	for _, want := range []string{"couldn't start: it crashed 4 times", "$ sudo box logs navidrome\n", "$ sudo box install tautulli\n"} {
		if !strings.Contains(screen, want) {
			t.Errorf("status doesn't say %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, "stale") || statusCode(f) != was {
		t.Errorf("exit %d, want %d, and no row for an app that runs:\n%s", statusCode(f), was, screen)
	}
}

func TestLogsOfAnAppThatIsOffAreTheOnesBoxSaved(t *testing.T) {
	root := t.TempDir()
	if err := snapshot.AddOff(root, snapshot.Off{Name: "navidrome", Fact: "f", Command: "c", Log: []string{"boom"}}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !printOffLog(&out, root, "navidrome") || out.String() != "boom\n" {
		t.Errorf("logs = %q", out.String())
	}
	if printOffLog(&out, root, "sonarr") {
		t.Error("an app box never turned off has a saved log")
	}
}
