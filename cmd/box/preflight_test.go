package main

// preflight_test.go proves the host check comes before the cluster: a refusal never
// reaches d.Bootstrap.

import (
	"errors"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
)

func TestARefusedPreflightNeverReachesBootstrap(t *testing.T) {
	refused := errors.New("the box's user (1000:1000) cannot write /srv/data")
	installed := false
	_, err := preflightThenBootstrap(
		func() error { return refused },
		func() (bootstrap.Result, error) {
			installed = true
			return bootstrap.Result{}, nil
		},
	)
	if !errors.Is(err, refused) {
		t.Fatalf("error = %v, want the preflight's own refusal", err)
	}
	if installed {
		t.Fatal("bootstrap ran after the preflight refused")
	}
}

func TestAPassingPreflightReachesBootstrap(t *testing.T) {
	var order []string
	if _, err := preflightThenBootstrap(
		func() error {
			order = append(order, "preflight")
			return nil
		},
		func() (bootstrap.Result, error) {
			order = append(order, "bootstrap")
			return bootstrap.Result{}, nil
		},
	); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(order, ","); got != "preflight,bootstrap" {
		t.Fatalf("order = %s, want preflight,bootstrap", got)
	}
}

// bootstrap makes the check only where nothing exists yet: an unattended fresh
// install that named its data path.
func TestPreflightNeededOnlyForAnUnattendedFreshDataPath(t *testing.T) {
	cases := []struct {
		name        string
		yes         bool
		dryRun      bool
		terminal    bool
		pathsInNode bool
		dataPath    bool
		grant       bool
		want        bool
	}{
		{"--yes writes a fresh data path", true, false, true, false, true, false, true},
		{"no terminal is unattended", false, false, false, false, true, false, true},
		{"a dry run writes nothing", true, true, true, false, true, false, false},
		{"a test node's paths are not checked", true, false, true, true, true, false, false},
		{"a run without --data-path has none", true, false, true, false, false, false, false},
		{"a grant means configure already answered", true, false, true, false, true, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := preflightNeeded(tc.yes, tc.dryRun, tc.terminal, tc.pathsInNode, tc.dataPath, tc.grant); got != tc.want {
				t.Fatalf("preflightNeeded = %v, want %v", got, tc.want)
			}
		})
	}
}
