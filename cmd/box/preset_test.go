package main

import (
	"flag"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/qbtpreset"
)

func TestPresetArgsTakesTheAppAndThePreset(t *testing.T) {
	cases := []struct {
		args   []string
		app    string
		preset string
		undo   bool
		err    string
	}{
		{args: []string{"qbittorrent", "10g+"}, app: "qbittorrent", preset: "10g+"},
		{args: []string{"qbittorrent", "--undo"}, app: "qbittorrent", undo: true},
		{args: []string{"--undo", "qbittorrent"}, app: "qbittorrent", undo: true},
		{args: []string{"qbittorrent", "10g+", "--plain"}, app: "qbittorrent", preset: "10g+"},
		{args: nil, err: "takes the app"},
		{args: []string{"qbittorrent", "10g+", "extra"}, err: "one preset"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			fs := flag.NewFlagSet("preset", flag.ContinueOnError)
			o := addPresetFlags(fs)
			app, preset, err := presetArgs(fs, tc.args)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if app != tc.app || preset != tc.preset || *o.undo != tc.undo {
				t.Fatalf("app = %q, preset = %q, undo = %v; want %q, %q, %v", app, preset, *o.undo, tc.app, tc.preset, tc.undo)
			}
		})
	}
}

func TestPresetFlagsAreTheCommandsOnly(t *testing.T) {
	fs := flag.NewFlagSet("preset", flag.ContinueOnError)
	o := addPresetFlags(fs)
	if err := fs.Parse([]string{
		"--undo", "--plain",
		"--grant", "/etc/example/seedboxes/alice.yaml",
		"--values", "/home/alice/.config/box/values.yaml",
		"--kubeconfig", "/home/alice/.kube/config",
		"--chart-repo", "oci://registry.example.com/charts/s5n",
	}); err != nil {
		t.Fatal(err)
	}
	if !*o.undo || !*o.plain {
		t.Fatalf("undo = %v, plain = %v, want both", *o.undo, *o.plain)
	}
	if *o.grantPath != "/etc/example/seedboxes/alice.yaml" || *o.valuesPath != "/home/alice/.config/box/values.yaml" {
		t.Fatalf("files = %q, %q", *o.grantPath, *o.valuesPath)
	}
	if *o.kubeconfig != "/home/alice/.kube/config" || *o.repo != "oci://registry.example.com/charts/s5n" {
		t.Fatalf("cluster and chart = %q, %q", *o.kubeconfig, *o.repo)
	}
	// --yes would be a run that stopped qBittorrent without an answer, so the command has
	// none.
	for _, name := range []string{"yes", "chart-version"} {
		if fs.Lookup(name) != nil {
			t.Errorf("--%s is a flag of preset", name)
		}
	}
}

func TestPresetRefusesWithoutATerminal(t *testing.T) {
	out, errOut, code := runHelp(t, "preset qbittorrent light")
	if code != 2 {
		t.Fatalf("exited %d, want 2\nstdout:\n%s", code, out)
	}
	if !strings.Contains(errOut, "terminal") {
		t.Fatalf("stderr does not say why: %s", errOut)
	}
	if strings.Contains(out, "Replace") {
		t.Fatalf("a pipe was asked a question:\n%s", out)
	}
}

func TestPresetRefusesAnotherApp(t *testing.T) {
	_, errOut, code := runHelp(t, "preset sonarr light")
	if code != 2 {
		t.Fatalf("exited %d, want 2: %s", code, errOut)
	}
	if !strings.Contains(errOut, qbtpreset.App) || !strings.Contains(errOut, `"sonarr"`) {
		t.Fatalf("stderr = %q, want the app refused by name", errOut)
	}
}

func TestPresetNeedsAPresetOrUndo(t *testing.T) {
	_, errOut, code := runHelp(t, "preset qbittorrent")
	if code != 2 || !strings.Contains(errOut, "one tuning") {
		t.Fatalf("exited %d: %s", code, errOut)
	}
	_, errOut, code = runHelp(t, "preset qbittorrent light --undo")
	if code != 2 || !strings.Contains(errOut, "nothing to do") {
		t.Fatalf("exited %d: %s", code, errOut)
	}
}
