package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/update"
)

// applyRelease is the release one `box apply` installs: the installed one, read
// from the cluster. Moving a release needs floors, snapshots and a health gate,
// which only `box update` does; anything else is a move and --chart-version is
// refused before the chart is loaded. A first apply installs the newest.
func applyRelease(ctx context.Context, opts release.Options, installed releaseReader) (release.Options, error) {
	state, err := installed(ctx)
	if err != nil {
		return opts, err
	}
	if opts.ChartVersion, err = keptVersion("apply", opts.ChartVersion, state); err != nil {
		return opts, err
	}
	return opts, nil
}

func refuseUnfinishedUpdate(state release.ReleaseState) error {
	if state.UnfinishedUpdate == "" {
		return nil
	}
	return errors.New("box update was interrupted. Run `sudo box update` to finish it")
}

func checkUpdateFinished(ctx context.Context, kubeconfig, namespace string) error {
	helm, err := newHelm(kubeconfig, namespace)
	if err != nil {
		return err
	}
	state, err := helm.State(ctx)
	if err != nil {
		return err
	}
	return refuseUnfinishedUpdate(state)
}

// keptVersion is the chart version a command that is not `box update` works
// with: the installed one. wanted is what the run asked for, empty for the
// newest, and any other version is a move, which update does.
func keptVersion(cmd, wanted string, state release.ReleaseState) (string, error) {
	if !state.Exists {
		return wanted, nil
	}
	if asked := strings.TrimSpace(wanted); asked != "" && asked != state.ChartVersion {
		return "", fmt.Errorf("%s keeps the installed release (%s): box update moves it to %s",
			cmd, state.ChartVersion, asked)
	}
	if err := update.CheckInstallFloor(state.ChartVersion); err != nil {
		return "", err
	}
	// Helm's own spelling, not the operator's.
	return state.ChartVersion, nil
}

// releaseReader is the release this box runs, read from its cluster; nil is a
// host with no box to ask.
type releaseReader func(context.Context) (release.ReleaseState, error)

// thisBoxRelease is the release a chart-loading command that is not `box update`
// keeps, read from the cluster this host records. No grant is a host box never
// ran on; a kubeconfig that does not resolve is a host not bootstrapped yet,
// which configure writes its files on and a migration refuses later. Anything
// else is an error: a Helm read that failed is not "no release".
func thisBoxRelease(kubeconfig, recordPath, grantPath, valuesPath string) (releaseReader, error) {
	if _, err := os.Stat(grantPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", grantPath, err)
	}
	sb, err := seedbox.Load(grantPath, valuesPath)
	if err != nil {
		return nil, err
	}
	namespace, err := sb.Namespace()
	if err != nil {
		// A grant that names no namespace names no release to read.
		return nil, nil
	}
	kc, err := resolveKubeconfig(kubeconfig, recordPath)
	if err != nil {
		return nil, nil
	}
	helm, err := newHelm(kc, namespace)
	if err != nil {
		return nil, err
	}
	return noUndeployedRelease(helm.State), nil
}

// noUndeployedRelease reads an undeployed release as no release to keep, so setup
// still rewrites the files before apply names the command that clears it.
func noUndeployedRelease(read releaseReader) releaseReader {
	return func(ctx context.Context) (release.ReleaseState, error) {
		state, err := read(ctx)
		if release.NoEarlierRevision(err) {
			return release.ReleaseState{}, nil
		}
		return state, err
	}
}

// keepInstalled pins a chart-loading command's flags to the release this box
// runs, before the chart is loaded: its catalog is what the command asks about
// and the release it applies is the one already deployed.
func keepInstalled(ctx context.Context, cmd string, flags *chartFlags, read releaseReader) error {
	if read == nil {
		return nil
	}
	state, err := read(ctx)
	if err != nil {
		return err
	}
	if err := refuseUnfinishedUpdate(state); err != nil {
		return err
	}
	version, err := keptVersion(cmd, *flags.version, state)
	if err != nil {
		return err
	}
	*flags.version = version
	return nil
}
