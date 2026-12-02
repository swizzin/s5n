package main

// preflight.go is bootstrap's host check before the cluster: a data path the apps
// cannot write refuses here, not as a wiring Job's first mkdir after k0s, the
// platform and the release exist.

import (
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/setup"
)

// preflightNeeded is bootstrap's host check only where nothing exists yet: an
// unattended fresh install that named its data path.
func preflightNeeded(yes, dryRun, terminal, pathsInNode, dataPathGiven, grantExists bool) bool {
	return (yes || !terminal) && !dryRun && !pathsInNode && dataPathGiven && !grantExists
}

// preflightThenBootstrap runs the host check before the cluster: a refusal never
// reaches d.Bootstrap.
func preflightThenBootstrap(preflight func() error, install func() (bootstrap.Result, error)) (bootstrap.Result, error) {
	if preflight != nil {
		if err := preflight(); err != nil {
			return bootstrap.Result{}, err
		}
	}
	return install()
}

// bootstrapPreflight builds the check, or nil when this run skips it.
func bootstrapPreflight(yes, dryRun, terminal, pathsInNode, dataPathGiven bool, grantPath string, opts setup.Options, out say.Reporter) func() error {
	if !preflightNeeded(yes, dryRun, terminal, pathsInNode, dataPathGiven, fileExists(grantPath)) {
		return nil
	}
	return func() error { return setup.Preflight(setup.LinuxPathHost{}, opts, out) }
}

// fileExists is whether a path leads to a file that is there.
func fileExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}
