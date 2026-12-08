package main

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// The login user runs box status without sudo: the row names the file and the
// command that can read it, never the kernel's word for the refusal.
func TestARootFileRefusalNamesSudoAndTheCommand(t *testing.T) {
	old := os.Args
	os.Args = []string{"box", "status", "--values", "/home/alice/.config/box/values.yaml"}
	defer func() { os.Args = old }()

	denied := &seedbox.RootFileError{Path: "/etc/s5n/seedboxes/root.yaml", Err: fs.ErrPermission}
	row := present(denied)
	subject, ok := say.SubjectOf(row)
	if !ok {
		t.Fatalf("present() = %v, want the one ✗ row", row)
	}
	if strings.Join(subject.Facts, " ") != "/etc/s5n/seedboxes/root.yaml is root's file" {
		t.Fatalf("the row's fact is %q, want the file it could not read", subject.Facts)
	}
	if subject.Command != "sudo box status" {
		t.Fatalf("the row's command is %q, want the command the person ran", subject.Command)
	}
	for _, text := range append([]string{subject.Why}, subject.Facts...) {
		if strings.Contains(text, "permission denied") {
			t.Fatalf("the row repeats the kernel's word: %q", text)
		}
	}
	// Rendered, it is the run's own gutter and a copyable command under it.
	var out strings.Builder
	(&say.Plain{Err: &out}).Error(row)
	want := "✗ /etc/s5n/seedboxes/root.yaml is root's file\n  $ sudo box status\n"
	if out.String() != want {
		t.Fatalf("row:\n%q\nwant:\n%q", out.String(), want)
	}
}

// Everything else is the command's own sentence, unchanged.
func TestAnOrdinaryFailureIsNotRewritten(t *testing.T) {
	err := errors.New("read /srv/s5n/data: no such file or directory")
	if got := present(err); got != err {
		t.Fatalf("present(%v) = %v, want it unchanged", err, got)
	}
}

// A command that refuses before it has a screen still says why, on stderr: a row
// written to a reporter whose writer is unset is a row nobody reads.
func TestARefusalWithNoScreenStillReachesStderr(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = w
	errOut().Rows([]say.Row{{Mark: say.MarkNeeds, Facts: []string{"another box command is running: try again when it ends"}}})
	os.Stderr = old
	w.Close()
	said, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(said), "another box command is running: try again when it ends") {
		t.Fatalf("stderr is %q, want the refusal's row", said)
	}
}
