package main

// fail.go is every command's top-level failure: the same ✗ row a run draws, in the
// same gutter, instead of a second voice (`box: ...`) for the arguments and the
// reads that happen before a reporter exists. A refusal over root's own file names
// the command that has to run with sudo, because the kernel's word for it is not
// one a person can act on (docs/output.md, rules 1 and 11).

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// fatal prints a command's failure as one ✗ row, with the run log's line when there
// is one, and exits with code: 2 for what the command line got wrong, 1 for a run
// that could not finish.
func fatal(err error, code int) {
	errOut().Error(present(err))
	os.Exit(code)
}

// errOut is a reporter over stderr alone: a command with no screen yet still writes
// its rows where a person reads them (`Plain` drops a row whose writer is unset).
func errOut() *say.Plain {
	return &say.Plain{W: os.Stderr, Err: os.Stderr, Log: runLog, LogPath: logPath(runLog)}
}

// present is the row a failure is drawn as: a read of root's own file a run without
// root cannot make says which command must run with sudo, never the raw refusal.
func present(err error) error {
	var denied *seedbox.RootFileError
	if !errors.As(err, &denied) || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	command := "box"
	if words := commandWords(os.Args[1:]); len(words) > 0 {
		command += " " + strings.Join(words, " ")
	}
	// One fact and the command under it, as docs/output.md draws a refusal: no name
	// column, so the `$` sits two columns in.
	return say.Subject{
		Facts:   []string{denied.Path + " is root's file"},
		Command: sudoCommand(command),
	}
}

// commandWords are the command a person typed, never a flag or its value: an answer
// given on the command line can be a secret, and a sudo line is printed.
func commandWords(args []string) []string {
	var words []string
	for _, arg := range args {
		if len(words) == 2 || strings.HasPrefix(arg, "-") {
			break
		}
		words = append(words, arg)
	}
	return words
}

// sudoCommand puts sudo in front of the command, as a person would type it.
func sudoCommand(command string) string {
	if strings.HasPrefix(command, "sudo ") {
		return command
	}
	return "sudo " + command
}

// usageError is a refusal that belongs with its usage text: the row, then the page
// it is about, then the exit. The page is what a person needs to see next.
func usageError(err error, usage string) {
	errOut().Error(present(err))
	fmt.Fprint(os.Stderr, usage)
	os.Exit(2)
}
