package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/update"
)

const (
	// logsCmd is the command's one spelling.
	logsCmd = "logs"
	// logsLines is how many lines are printed when --lines is not passed.
	logsLines = 100
)

type logsFlags struct {
	follow     *bool
	previous   *bool
	lines      *int64
	record     *string
	grantPath  *string
	valuesPath *string
	kubeconfig *string
}

func addLogsFlags(fs *flag.FlagSet) *logsFlags {
	status := addStatusFlags(fs)
	o := &logsFlags{
		follow:     fs.Bool("follow", false, "keep printing new lines until Ctrl-C or the app stops (-f for short)"),
		previous:   fs.Bool("previous", false, "print the run before the app last restarted"),
		lines:      fs.Int64("lines", logsLines, fmt.Sprintf("how many lines to print, from the end (default: %d)", logsLines)),
		record:     status.record,
		grantPath:  status.grantPath,
		valuesPath: status.valuesPath,
		kubeconfig: status.kubeconfig,
	}
	fs.BoolVar(o.follow, "f", false, "the same as --follow")
	return o
}

// logsArgs parses the app, with flags on either side of it.
func logsArgs(fs *flag.FlagSet, o *logsFlags, args []string) (string, error) {
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() == 0 {
		return "", errors.New("box logs takes the app: box logs <app>")
	}
	app := fs.Arg(0)
	if err := fs.Parse(fs.Args()[1:]); err != nil {
		return "", err
	}
	switch {
	case fs.NArg() != 0:
		return "", fmt.Errorf("box logs takes one app: %q is not a flag", strings.Join(fs.Args(), " "))
	case *o.lines < 0:
		return "", errors.New("--lines takes 0 or more")
	case *o.follow && *o.previous:
		return "", errors.New("--previous is a run that has ended, so --follow has nothing to wait for")
	}
	return app, nil
}

// runLogs prints one app's log, as the app wrote it.
func runLogs(ctx context.Context, args []string) {
	fs := flag.NewFlagSet(logsCmd, flag.ExitOnError)
	usageFor(fs, logsHelp)
	o := addLogsFlags(fs)
	app, err := logsArgs(fs, o, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	if err := printLogs(ctx, o, app, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(1)
	}
}

// logsReader is what printLogs asks for one app's log; the cluster is the real one.
type logsReader interface {
	Logs(context.Context, string, update.LogOptions) (io.ReadCloser, error)
}

// logsWorkloads is the one cluster read; a test hands it its own.
var logsWorkloads = func(kc, namespace string) (logsReader, error) {
	return update.NewWorkloads(kc, namespace, release.ReleaseName)
}

func printLogs(ctx context.Context, o *logsFlags, app string, out io.Writer) error {
	sb, err := seedbox.Load(*o.grantPath, *o.valuesPath)
	if err != nil {
		return err
	}
	namespace, err := sb.Namespace()
	if err != nil {
		return err
	}
	kc, err := release.ResolveKubeconfig(*o.kubeconfig, os.Getenv("KUBECONFIG"), bootstrap.FilesystemRecords{Path: *o.record})
	if err != nil {
		return err
	}
	w, err := logsWorkloads(kc, namespace)
	if err != nil {
		return err
	}
	stream, err := w.Logs(ctx, app, update.LogOptions{Lines: *o.lines, Follow: *o.follow, Previous: *o.previous})
	if err != nil {
		return err
	}
	defer stream.Close()
	// Ctrl-C is how --follow ends.
	if _, err := io.Copy(out, stream); err != nil && ctx.Err() == nil {
		return fmt.Errorf("read %s's logs: %w", app, err)
	}
	return nil
}
