package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/swizzin/s5n/internal/release"
)

func TestAMigrationKeepsThePasswordsOfItsFirstInstall(t *testing.T) {
	run := startRun{on: []string{"navidrome", "calibre-web", "plex"}, bad: []string{"navidrome"}}
	steps := run.steps(t, &bytes.Buffer{})
	install := steps.install
	steps.install = func(ctx context.Context) (release.Result, error) {
		res, err := install(ctx)
		if run.installs == 1 {
			res.Passwords = []release.AppPassword{{App: "calibre-web", Password: "made"}, {App: "navidrome", Password: "unused"}}
		}
		return res, err
	}
	res, err := steps.run(t.Context())
	if err != nil || len(res.Passwords) != 1 || res.Passwords[0].App != "calibre-web" {
		t.Errorf("passwords = %+v, %v; want calibre-web's alone", res.Passwords, err)
	}
}
