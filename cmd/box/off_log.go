package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/snapshot"
	"github.com/swizzin/s5n/internal/update"
)

const (
	offLogLines = 10
	offLogWidth = 300
)

// lastLines is the end of an app's log, for the screen: the run it is in, or the one before when
// this one has said nothing yet (#576).
func lastLines(ctx context.Context, w logsReader, name string) []string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for _, previous := range []bool{false, true} {
		stream, err := w.Logs(ctx, name, update.LogOptions{Lines: offLogLines, Previous: previous})
		if err != nil {
			continue
		}
		lines := tail(stream)
		stream.Close()
		if len(lines) > 0 {
			return lines
		}
	}
	return nil
}

// tail keeps the start of each of the last lines: one long line must not use up the read and
// hide the error after it (#576).
func tail(from io.Reader) []string {
	in := bufio.NewReaderSize(from, 4*offLogWidth)
	var lines []string
	for {
		line, more, err := in.ReadLine()
		if err != nil {
			return lines
		}
		if text := offLine(string(line)); text != "" {
			lines = append(lines, text)
			lines = lines[max(0, len(lines)-offLogLines):]
		}
		for more && err == nil {
			_, more, err = in.ReadLine()
		}
	}
}

func offLine(line string) string {
	text := []rune(say.Printable(line))
	if len(text) > offLogWidth {
		return string(text[:offLogWidth]) + "…"
	}
	return string(text)
}

// printOffLog is `box logs` for an app that is off: the lines box saved (#576).
func printOffLog(out io.Writer, root, app string) bool {
	records, err := snapshot.LoadOff(root)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(records, func(off snapshot.Off) bool { return off.Name == app })
	if i < 0 {
		return false
	}
	off := records[i]
	for _, line := range off.Log {
		fmt.Fprintln(out, line)
	}
	fmt.Fprintf(os.Stderr, "%s is off: %s. To turn it on:\n  $ %s\n", off.Name, off.Fact, off.Command)
	return true
}
