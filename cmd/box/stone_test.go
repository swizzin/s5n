package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/selfupdate"
	"github.com/swizzin/s5n/internal/update"
)

func stoneFlags(t *testing.T, args ...string) *updateFlags {
	t.Helper()
	var o *updateFlags
	parse(t, "update", func(fs *flag.FlagSet) { o = addUpdateFlags(fs) }, args...)
	return o
}

// states serves one installed release per read, ending with not-existing once
// the queue is empty only when listed; each test ends at or above the floor.
func states(versions ...string) func(context.Context) (string, bool, error) {
	i := 0
	return func(context.Context) (string, bool, error) {
		if i >= len(versions) {
			return "", false, nil
		}
		v := versions[i]
		i++
		return v, true, nil
	}
}

func TestStoneArgsAreMinimalAndCarryTheRunsFiles(t *testing.T) {
	t.Setenv("HOME", "/home/tester")
	minimal := stoneFlags(t)
	step := update.StoneStep{Installed: "0.6.0", Stone: "0.8.25", Floor: "0.9.0", Reach: "0.9.30"}
	if got, want := stoneArgs(minimal, false, false, step), []string{"update", "--hold-box", "--chart-version", "0.9.30", "--values", "/home/tester/.config/box/values.yaml", "--grant", "/etc/s5n/seedboxes/root.yaml"}; !slices.Equal(got, want) {
		t.Fatalf("stoneArgs(defaults) = %v, want %v", got, want)
	}

	custom := stoneFlags(t,
		"--values", "/tmp/example-values.yaml",
		"--grant", "/tmp/example-grant.yaml",
		"--kubeconfig", "/tmp/example-kubeconfig",
		"--record", "/tmp/example-record.yaml",
		"--chart-repo", "oci://registry.example.com/charts/s5n",
		"--yes", "--plain")
	want := []string{
		"update", "--hold-box", "--chart-version", "0.9.30",
		"--values", "/tmp/example-values.yaml",
		"--grant", "/tmp/example-grant.yaml",
		"--kubeconfig", "/tmp/example-kubeconfig",
		"--record", "/tmp/example-record.yaml",
		"--chart-repo", "oci://registry.example.com/charts/s5n",
		"--yes", "--plain",
	}
	if got := stoneArgs(custom, true, true, step); !slices.Equal(got, want) {
		t.Fatalf("stoneArgs(custom) = %v, want %v", got, want)
	}
}

func TestStepOverRunsEachStoneAndContinuesPastTheFloor(t *testing.T) {
	history := []update.FloorRaise{
		{Floor: "0.9.0", Stone: "0.8.25"},
		{Floor: "1.0.0", Stone: "0.9.30"},
	}
	releases := []release.Published{
		{Version: "0.9.0", MinBox: "0.8.0"},
		{Version: "0.9.30", MinBox: "0.8.25"},
		{Version: "1.0.0", MinBox: "0.9.0"},
	}
	type run struct {
		version string
		args    []string
	}
	var ran []run
	var out bytes.Buffer
	m := stoneMachine{
		Floor:     "1.0.0",
		History:   history,
		Installed: states("0.8.0", "0.9.30", "1.0.0"),
		Releases:  func(context.Context, string) ([]release.Published, error) { return releases, nil },
		Run: func(_ context.Context, version string, args []string, _ io.Reader, _, _ io.Writer) error {
			ran = append(ran, run{version: version, args: args})
			return nil
		},
	}
	o := stoneFlags(t, "--values", "/tmp/example-values.yaml")
	handled, err := m.stepOver(context.Background(), &say.Plain{W: &out}, o, false, false)
	if err != nil {
		t.Fatalf("stepOver: %v", err)
	}
	if handled {
		t.Fatal("stepOver reported a done check on a run that should continue to the chart update")
	}
	wantRuns := []run{
		{version: "0.8.25", args: []string{"update", "--hold-box", "--chart-version", "0.9.30", "--values", "/tmp/example-values.yaml", "--grant", "/etc/s5n/seedboxes/root.yaml"}},
		{version: "0.9.30", args: []string{"update", "--hold-box", "--chart-version", "1.0.0", "--values", "/tmp/example-values.yaml", "--grant", "/etc/s5n/seedboxes/root.yaml"}},
	}
	if len(ran) != len(wantRuns) {
		t.Fatalf("ran %+v, want %+v", ran, wantRuns)
	}
	for i := range wantRuns {
		if ran[i].version != wantRuns[i].version || !slices.Equal(ran[i].args, wantRuns[i].args) {
			t.Fatalf("run %d = %+v, want %+v", i, ran[i], wantRuns[i])
		}
	}
	transcript := out.String()
	for _, want := range []string{
		"release 0.8.0 is below the install floor 1.0.0\nupdating to 0.9.30 with box 0.8.25\n",
		"updated to 0.9.30 with box 0.8.25\n",
		"release 0.9.30 is below the install floor 1.0.0\nupdating to 1.0.0 with box 0.9.30\n",
		"updated to 1.0.0 with box 0.9.30\n",
	} {
		if !strings.Contains(transcript, want) {
			t.Fatalf("transcript %q does not say %q", transcript, want)
		}
	}
}

func TestStepOverCheckListsTheStonesAndRunsNothing(t *testing.T) {
	history := []update.FloorRaise{
		{Floor: "0.9.0", Stone: "0.8.25"},
		{Floor: "1.0.0", Stone: "0.9.30"},
	}
	releases := []release.Published{
		{Version: "0.9.0", MinBox: "0.8.0"},
		{Version: "0.9.30", MinBox: "0.8.25"},
		{Version: "1.0.0", MinBox: "0.9.0"},
	}
	var out bytes.Buffer
	m := stoneMachine{
		Floor:     "1.0.0",
		History:   history,
		Installed: states("0.8.0"),
		Releases:  func(context.Context, string) ([]release.Published, error) { return releases, nil },
		Run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
			t.Error("--check ran a stone")
			return nil
		},
	}
	o := stoneFlags(t, "--values", "/tmp/example-values.yaml", "--check")
	handled, err := m.stepOver(context.Background(), &say.Plain{W: &out}, o, true, true)
	if err != nil {
		t.Fatalf("stepOver --check: %v", err)
	}
	if !handled {
		t.Fatal("stepOver --check did not stop the run after listing stones")
	}
	transcript := out.String()
	for _, want := range []string{
		"release 0.8.0 is below the install floor 1.0.0\nupdating to 0.9.30 with box 0.8.25\n",
		"release 0.9.30 is below the install floor 1.0.0\nupdating to 1.0.0 with box 0.9.30\n",
	} {
		if !strings.Contains(transcript, want) {
			t.Fatalf("transcript %q does not say %q", transcript, want)
		}
	}
	if strings.Contains(transcript, "updated to") {
		t.Fatalf("--check said a stone finished: %q", transcript)
	}
}

func TestStepOverRefusesAnInstallOlderThanTheOldestRelease(t *testing.T) {
	var out bytes.Buffer
	m := stoneMachine{
		Floor:     "0.6.0",
		History:   []update.FloorRaise{},
		Installed: states("0.5.0"),
		Releases:  func(context.Context, string) ([]release.Published, error) { return nil, nil },
		Run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
			t.Error("a stone ran for an install no table row covers")
			return nil
		},
	}
	o := stoneFlags(t, "--values", "/tmp/example-values.yaml")
	_, err := m.stepOver(context.Background(), &say.Plain{W: &out}, o, false, false)
	if err == nil || !strings.Contains(err.Error(), "older than 0.6.0") || !strings.Contains(err.Error(), "oldest release box updates") {
		t.Fatalf("stepOver = %v, want the explicit below-oldest refusal", err)
	}
	if out.Len() != 0 {
		t.Fatalf("a refused step printed %q", out.String())
	}
}

// An install older than 0.6.0 is refused before the registry is listed, in both
// a run and --check.
func TestStepOverRefusesAnInstallOlderThanTheOldestBeforeListing(t *testing.T) {
	for _, check := range []bool{false, true} {
		name := "run"
		if check {
			name = "check"
		}
		t.Run(name, func(t *testing.T) {
			listed := 0
			ran := false
			m := stoneMachine{
				Floor:     update.InstallFloor,
				History:   update.FloorHistory,
				Installed: states("0.5.9"),
				Releases: func(context.Context, string) ([]release.Published, error) {
					listed++
					return nil, errors.New("the chart registry did not answer")
				},
				Run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
					ran = true
					return nil
				},
			}
			args := []string{"--values", "/tmp/example-values.yaml"}
			if check {
				args = append(args, "--check")
			}
			o := stoneFlags(t, args...)
			var out bytes.Buffer
			handled, err := m.stepOver(context.Background(), &say.Plain{W: &out}, o, false, false)
			if err == nil || !strings.Contains(err.Error(), "older than 0.6.0") || !strings.Contains(err.Error(), "oldest release box updates") {
				t.Fatalf("stepOver = %v, want the explicit below-oldest refusal", err)
			}
			if handled || ran {
				t.Fatalf("handled = %v, ran = %v; want no stone for an old install", handled, ran)
			}
			if listed != 0 {
				t.Fatalf("stepOver listed the registry %d times before refusing an install older than 0.6.0", listed)
			}
		})
	}
}

// The stone's reach cannot pass a named --chart-version, and a target below the
// floor is refused before any listing or stone.
func TestStepOverStopsTheStoneAtANamedChartVersion(t *testing.T) {
	releases := []release.Published{
		{Version: "0.8.32", MinBox: "0.8.32", UpgradeFrom: "0.6.0"},
		{Version: "0.8.35", MinBox: "0.8.32", UpgradeFrom: "0.6.0"},
		{Version: "0.9.0", MinBox: "0.9.0", UpgradeFrom: "0.8.32"},
	}
	for _, tc := range []struct {
		name      string
		target    string
		installed []string
		wantReach string
		check     bool
		wantRuns  int
		handled   bool
	}{
		{name: "target at the floor", target: "0.8.32", installed: []string{"0.8.31", "0.8.32"}, wantReach: "0.8.32", wantRuns: 1},
		{name: "target above the floor", target: "0.9.0", installed: []string{"0.8.31", "0.8.35"}, wantReach: "0.8.35", wantRuns: 1},
		{name: "check names the same reach", target: "0.8.32", installed: []string{"0.8.31"}, wantReach: "0.8.32", check: true, wantRuns: 0, handled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runStoneTargetCase(t, releases, tc.target, tc.installed, tc.wantReach, tc.check, tc.wantRuns, tc.handled)
		})
	}
}

func runStoneTargetCase(t *testing.T, releases []release.Published, target string, installed []string, wantReach string, check bool, wantRuns int, handledWant bool) {
	t.Helper()
	var ran [][]string
	var out bytes.Buffer
	m := stoneMachine{
		Floor:     update.InstallFloor,
		History:   update.FloorHistory,
		Installed: states(installed...),
		Releases:  func(context.Context, string) ([]release.Published, error) { return releases, nil },
		Run: func(_ context.Context, _ string, args []string, _ io.Reader, _, _ io.Writer) error {
			ran = append(ran, args)
			return nil
		},
	}
	args := []string{"--values", "/tmp/example-values.yaml", "--chart-version", target}
	if check {
		args = append(args, "--check")
	}
	o := stoneFlags(t, args...)
	handled, err := m.stepOver(context.Background(), &say.Plain{W: &out}, o, false, false)
	if err != nil {
		t.Fatalf("stepOver: %v\n%s", err, out.String())
	}
	if handled != handledWant {
		t.Fatalf("handled = %v, want %v", handled, handledWant)
	}
	if len(ran) != wantRuns {
		t.Fatalf("stones run = %v, want %d", ran, wantRuns)
	}
	if check {
		checkStoneOutput(t, out.String(), installed[0], wantReach)
		return
	}
	if len(ran) == 0 || !slices.Contains(ran[0], "--chart-version") {
		t.Fatalf("stone args = %v, want --chart-version", ran)
	}
	if got := ran[0][slices.Index(ran[0], "--chart-version")+1]; got != wantReach {
		t.Fatalf("stone reached %s, want %s for the named target", got, wantReach)
	}
}

func checkStoneOutput(t *testing.T, output, installed, wantReach string) {
	t.Helper()
	for _, want := range []string{
		"release " + installed + " is below the install floor 0.8.32",
		"updating to " + wantReach + " with box 0.8.32",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("--check output %q does not name %q", output, want)
		}
	}
	if strings.Contains(output, "0.8.35") {
		t.Fatalf("--check listed a reach past the named target: %q", output)
	}
}

func TestStepOverRefusesANamedTargetBelowTheFloor(t *testing.T) {
	listed, ran := 0, false
	m := stoneMachine{
		Floor:     update.InstallFloor,
		History:   update.FloorHistory,
		Installed: states("0.8.31"),
		Releases: func(context.Context, string) ([]release.Published, error) {
			listed++
			return []release.Published{{Version: "0.8.35", MinBox: "0.8.32", UpgradeFrom: "0.6.0"}}, nil
		},
		Run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
			ran = true
			return nil
		},
	}
	for _, target := range []string{"0.8.31", "0.6.0"} {
		t.Run(target, func(t *testing.T) {
			listed, ran = 0, false
			var out bytes.Buffer
			o := stoneFlags(t, "--values", "/tmp/example-values.yaml", "--chart-version", target)
			handled, err := m.stepOver(context.Background(), &say.Plain{W: &out}, o, false, false)
			if err == nil || !strings.Contains(err.Error(), "--chart-version "+target) || !strings.Contains(err.Error(), "below the install floor 0.8.32") {
				t.Fatalf("stepOver = %v, want a refusal naming the target and floor", err)
			}
			if handled || ran || listed != 0 {
				t.Fatalf("handled=%v ran=%v listed=%d; want nothing run or listed for a target below the floor", handled, ran, listed)
			}
		})
	}
}

func TestStepOverPropagatesTheStonesExitStatus(t *testing.T) {
	history := []update.FloorRaise{{Floor: "0.9.0", Stone: "0.8.25"}}
	releases := []release.Published{{Version: "0.9.0", MinBox: "0.8.0"}}
	var out bytes.Buffer
	m := stoneMachine{
		Floor:     "0.9.0",
		History:   history,
		Installed: states("0.6.0"),
		Releases:  func(context.Context, string) ([]release.Published, error) { return releases, nil },
		Run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
			return selfupdate.StoneExit{Version: "0.8.25", Code: 7}
		},
	}
	o := stoneFlags(t, "--values", "/tmp/example-values.yaml")
	_, err := m.stepOver(context.Background(), &say.Plain{W: &out}, o, false, false)
	if err == nil {
		t.Fatal("a failed stone did not stop the run")
	}
	var exit selfupdate.StoneExit
	if !errors.As(err, &exit) || exit.Code != 7 {
		t.Fatalf("stepOver returned %v, want the stone's exit status", err)
	}
	if got := exitStatus(err); got != 7 {
		t.Fatalf("exitStatus = %d, want the stone's 7", got)
	}
	if got := exitStatus(errors.New("other")); got != 1 {
		t.Fatalf("exitStatus(other) = %d, want 1", got)
	}
	if strings.Contains(out.String(), "updated to") {
		t.Fatalf("a failed stone printed a success line: %q", out.String())
	}
}

func TestStepOverAtTheFloorContinuesToTheChartUpdate(t *testing.T) {
	var out bytes.Buffer
	m := stoneMachine{
		Floor:     update.InstallFloor,
		History:   update.FloorHistory,
		Installed: states(update.InstallFloor),
		Releases: func(context.Context, string) ([]release.Published, error) {
			t.Error("the registry was listed when no stone was needed")
			return nil, nil
		},
		Run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
			t.Error("a stone ran at the floor")
			return nil
		},
	}
	o := stoneFlags(t, "--values", "/tmp/example-values.yaml")
	handled, err := m.stepOver(context.Background(), &say.Plain{W: &out}, o, false, false)
	if err != nil {
		t.Fatalf("stepOver: %v", err)
	}
	if handled || out.Len() != 0 {
		t.Fatalf("at the floor stepOver = (%v, %q), want continue and no lines", handled, out.String())
	}
}

// A malformed values file does not stop the floor pass: the stone runs first,
// and only a run that still has work parses values strictly.
func TestUpdateBeforeStrictRunsStonesBeforeParsingValues(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "cluster.yaml")
	if err := os.WriteFile(record, []byte(fmt.Sprintf("kubeconfig: %q\n", kubeconfig)), 0o600); err != nil {
		t.Fatal(err)
	}
	grant := filepath.Join(dir, "root.yaml")
	if err := os.WriteFile(grant, []byte("namespace: alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(values, []byte("1: bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", "")
	for _, tc := range []struct {
		name          string
		installed     []string
		check         bool
		wantStone     string
		wantHandled   bool
		wantValuesErr bool
	}{
		{"the stone runs before values parse", []string{"0.8.31", "0.8.32"}, false, "0.8.32", false, true},
		{"no stone still reports the values error", []string{"0.8.32"}, false, "", false, true},
		{"check stops before values parse", []string{"0.8.31"}, true, "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runUpdateBeforeStrictCase(t, kubeconfig, grant, record, values, tc.installed, tc.check, tc.wantStone, tc.wantHandled, tc.wantValuesErr)
		})
	}
}

func runUpdateBeforeStrictCase(t *testing.T, kubeconfig, grant, record, values string, installed []string, check bool, wantStone string, wantHandled, wantValuesErr bool) {
	t.Helper()
	var ran []string
	machine := func(kc, namespace string) stoneMachine {
		if kc != kubeconfig {
			t.Errorf("stone pass read kubeconfig %q, want %q", kc, kubeconfig)
		}
		if namespace != "alice" {
			t.Errorf("stone pass read namespace %q, want alice", namespace)
		}
		return stoneMachine{
			Floor:     update.InstallFloor,
			History:   update.FloorHistory,
			Installed: states(installed...),
			Releases: func(context.Context, string) ([]release.Published, error) {
				return []release.Published{
					{Version: "0.8.32", MinBox: "0.8.32", UpgradeFrom: "0.6.0"},
					{Version: "0.8.33", MinBox: "0.8.32", UpgradeFrom: "0.6.0"},
				}, nil
			},
			Run: func(_ context.Context, version string, _ []string, _ io.Reader, _, _ io.Writer) error {
				ran = append(ran, version)
				return nil
			},
		}
	}
	args := []string{"--values", values, "--grant", grant, "--record", record}
	if check {
		args = append(args, "--check")
	}
	o := stoneFlags(t, args...)
	var out bytes.Buffer
	handled, floorErr, valuesErr := updateBeforeStrict(context.Background(), o, &say.Plain{W: &out}, false, false, machine)
	if floorErr != nil {
		t.Fatalf("updateBeforeStrict floor: %v\n%s", floorErr, out.String())
	}
	if handled != wantHandled {
		t.Fatalf("handled = %v, want %v", handled, wantHandled)
	}
	if wantStone == "" {
		if len(ran) != 0 {
			t.Fatalf("stones run = %v, want none", ran)
		}
	} else if !slices.Equal(ran, []string{wantStone}) {
		t.Fatalf("stones run = %v, want [%s] before values parse", ran, wantStone)
	}
	if wantValuesErr {
		if valuesErr == nil || !strings.Contains(valuesErr.Error(), "mapping keys must be plain strings") {
			t.Fatalf("values error = %v, want the strict malformed-values error", valuesErr)
		}
	} else if valuesErr != nil {
		t.Fatalf("values error = %v, want none when the run stopped before update", valuesErr)
	}
}

// The kubeconfig reader is floor-stable: it reads the oldest record's
// kubeconfig line and ignores keys a later box may add.
func TestFloorKubeconfigReadsTheOldestRecordShapeAndIgnoresUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "cluster.yaml")
	body := fmt.Sprintf(`source: external
kubeconfig: %q
distribution: k3s
nodes: 1
platform:
  gateway-api: auto
  loadbalancer: auto
  gateway: auto
  cert-manager: auto
futureKey: true
`, kubeconfig)
	if err := os.WriteFile(record, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (bootstrap.FilesystemRecords{Path: record}).Load(); err == nil {
		t.Fatal("bootstrap's strict reader accepted the unknown key, so the test's premise is gone")
	}
	t.Setenv("KUBECONFIG", "")
	got, err := floorKubeconfig("", record)
	if err != nil {
		t.Fatalf("floorKubeconfig: %v", err)
	}
	if got != kubeconfig {
		t.Fatalf("floorKubeconfig = %q, want %q", got, kubeconfig)
	}
}

// The namespace reader is floor-stable: it reads the oldest grant's top-level
// namespace key and ignores keys a later box may add or drop.
func TestFloorNamespaceReadsTheOldestGrantShapeAndIgnoresUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	grant := filepath.Join(dir, "root.yaml")
	body := `namespace: alice
gateway:
  host: box.example.com
apps:
  sonarr:
    enabled: true
futureKey: true
`
	if err := os.WriteFile(grant, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := floorNamespace(grant)
	if err != nil {
		t.Fatalf("floorNamespace: %v", err)
	}
	if got != "alice" {
		t.Fatalf("floorNamespace = %q, want alice", got)
	}
	if _, err := seedbox.Load(grant, filepath.Join(dir, "values.yaml")); err == nil ||
		!strings.Contains(err.Error(), "apps.sonarr.enabled") || !strings.Contains(err.Error(), "futureKey") {
		t.Fatalf("the strict grant check accepted the old shape or unknown key: %v", err)
	}
}

// The stone pass runs before hostconf or the strict grant check reads the
// install's files: an old grant and host file the strict parsers refuse still
// let a stone move the installed release.
func TestFloorStonesRunsBeforeStrictParsersReadTheInstall(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "cluster.yaml")
	body := fmt.Sprintf(`source: external
kubeconfig: %q
futureKey: true
`, kubeconfig)
	if err := os.WriteFile(record, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	grant := filepath.Join(dir, "root.yaml")
	if err := os.WriteFile(grant, []byte("namespace: alice\ngateway:\n  host: box.example.com\nallow: [all]\nfutureKey: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := hostconf.Path(record)
	if err := os.WriteFile(host, []byte("future:\n  key: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := (bootstrap.FilesystemRecords{Path: record}).Load(); err == nil {
		t.Fatal("the strict cluster record parser accepted the old/new shape")
	}
	if _, _, err := hostconf.Load(host); err == nil {
		t.Fatal("hostconf.Load accepted the unknown key")
	}
	if _, err := seedbox.Load(grant, filepath.Join(dir, "values.yaml")); err == nil || !strings.Contains(err.Error(), "futureKey") {
		t.Fatalf("the strict grant check accepted the unknown key: %v", err)
	}

	t.Setenv("KUBECONFIG", "")
	values := filepath.Join(dir, "values.yaml")
	o := stoneFlags(t, "--values", values, "--grant", grant, "--record", record)
	var ran []string
	machine := func(kc, namespace string) stoneMachine {
		if kc != kubeconfig {
			t.Errorf("stone pass read kubeconfig %q, want %q", kc, kubeconfig)
		}
		if namespace != "alice" {
			t.Errorf("stone pass read namespace %q, want alice", namespace)
		}
		return stoneMachine{
			Floor:     "0.9.0",
			History:   []update.FloorRaise{{Floor: "0.9.0", Stone: "0.8.25"}},
			Installed: states("0.6.0", "0.9.0"),
			Releases: func(context.Context, string) ([]release.Published, error) {
				return []release.Published{{Version: "0.9.0", MinBox: "0.8.0"}}, nil
			},
			Run: func(_ context.Context, version string, _ []string, _ io.Reader, _, _ io.Writer) error {
				ran = append(ran, version)
				return nil
			},
		}
	}
	var out bytes.Buffer
	handled, err := floorStones(context.Background(), o, &say.Plain{W: &out}, true, true, machine)
	if err != nil {
		t.Fatalf("floorStones: %v\n%s", err, out.String())
	}
	if handled {
		t.Fatal("floorStones stopped as a --check on a run that should continue")
	}
	if !slices.Equal(ran, []string{"0.8.25"}) {
		t.Fatalf("stones run = %v, want the one stone before the strict parsers", ran)
	}
}

func TestFloorStonesStepsAsideWhenTheInstallCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "cluster.yaml")
	if err := os.WriteFile(record, []byte(fmt.Sprintf("kubeconfig: %q\n", kubeconfig)), 0o600); err != nil {
		t.Fatal(err)
	}
	grant := filepath.Join(dir, "root.yaml")
	if err := os.WriteFile(grant, []byte("namespace: alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", "")
	values := filepath.Join(dir, "values.yaml")
	unreachable := func(context.Context) (string, bool, error) {
		return "", false, errors.New("the cluster does not answer")
	}
	for _, tt := range []struct {
		name  string
		grant string
		read  func(context.Context) (string, bool, error)
	}{
		{"no grant", filepath.Join(dir, "missing.yaml"), states("0.6.0")},
		{"cluster down", grant, unreachable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := stoneFlags(t, "--values", values, "--grant", tt.grant, "--record", record)
			ran := false
			machine := func(string, string) stoneMachine {
				return stoneMachine{
					Floor:     "0.9.0",
					History:   []update.FloorRaise{{Floor: "0.9.0", Stone: "0.8.25"}},
					Installed: tt.read,
					Releases: func(context.Context, string) ([]release.Published, error) {
						return []release.Published{{Version: "0.9.0", MinBox: "0.8.0"}}, nil
					},
					Run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error {
						ran = true
						return nil
					},
				}
			}
			var out bytes.Buffer
			handled, err := floorStones(context.Background(), o, &say.Plain{W: &out}, true, true, machine)
			if err != nil || handled || ran {
				t.Fatalf("handled %v, ran %v, err %v: the pass should step aside\n%s", handled, ran, err, out.String())
			}
			if !strings.Contains(out.String(), "not checking the install floor") {
				t.Errorf("no line says the floor was not checked:\n%s", out.String())
			}
		})
	}
}

// --rollback-box reverts box only: below the floor it still runs no stone.
func TestFloorStonesLeaveRollbackBoxAlone(t *testing.T) {
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "cluster.yaml")
	if err := os.WriteFile(record, []byte(fmt.Sprintf("kubeconfig: %q\n", kubeconfig)), 0o600); err != nil {
		t.Fatal(err)
	}
	grant := filepath.Join(dir, "root.yaml")
	if err := os.WriteFile(grant, []byte("namespace: alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", "")
	o := stoneFlags(t, "--values", filepath.Join(dir, "values.yaml"), "--grant", grant, "--record", record, "--rollback-box")
	machine := func(string, string) stoneMachine {
		return stoneMachine{
			Floor:     "0.9.0",
			History:   []update.FloorRaise{{Floor: "0.9.0", Stone: "0.8.25"}},
			Installed: states("0.6.0", "0.9.0"),
			Releases: func(context.Context, string) ([]release.Published, error) {
				return []release.Published{{Version: "0.9.0", MinBox: "0.8.0"}}, nil
			},
			Run: func(_ context.Context, version string, _ []string, _ io.Reader, _, _ io.Writer) error {
				t.Errorf("--rollback-box ran stone %s", version)
				return nil
			},
		}
	}
	var out bytes.Buffer
	handled, err := floorStones(context.Background(), o, &say.Plain{W: &out}, true, true, machine)
	if err != nil || handled {
		t.Fatalf("floorStones = %v, %v; want false, nil so only the box rollback runs\n%s", handled, err, out.String())
	}
}
