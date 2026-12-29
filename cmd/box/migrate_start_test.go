package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	chartvalues "helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"

	"github.com/swizzin/s5n/internal/migrate/apply"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/snapshot"
	"github.com/swizzin/s5n/internal/update"
)

var errNotReady = errors.New("not ready")

type startRun struct {
	on, bad  []string
	slow     int
	then     error
	readErr  error
	writeErr error
	installs int
	off      []string
	kept     []snapshot.Off
}

func (r *startRun) instances() []seedbox.Instance {
	var on []seedbox.Instance
	for _, name := range r.on {
		if !slices.Contains(r.off, name) {
			app, _, _ := strings.Cut(name, "-4k")
			on = append(on, seedbox.Instance{App: app, Name: name})
		}
	}
	return on
}

func (r *startRun) values() map[string]any {
	apps := map[string]any{}
	for _, inst := range r.instances() {
		cfg, _ := apps[inst.App].(map[string]any)
		if cfg == nil {
			cfg = map[string]any{"enabled": true, "instances": []any{}}
			apps[inst.App] = cfg
		}
		suffix := strings.TrimPrefix(strings.TrimPrefix(inst.Name, inst.App), "-")
		cfg["instances"] = append(cfg["instances"].([]any), map[string]any{"suffix": suffix, "enabled": true})
	}
	return map[string]any{"apps": apps}
}

func anyValues(map[string]any) error { return nil }

func (r *startRun) broken() []update.Broken {
	var broken []update.Broken
	for _, inst := range r.instances() {
		if slices.Contains(r.bad, inst.Name) {
			broken = append(broken, update.Broken{App: inst.Name, Restarts: 3})
		}
	}
	return broken
}

func (r *startRun) steps(t *testing.T, out *bytes.Buffer) startWithout {
	cat := chartCatalog(t)
	late := &lateFailure{Reporter: &say.Plain{W: out}}
	return startWithout{
		out:  &say.Plain{W: out},
		late: late,
		log:  func(context.Context, string) []string { return nil },
		keep: func(off ...snapshot.Off) error {
			r.kept = append(r.kept, off...)
			return nil
		},
		versions: []apply.AppVersion{{App: "navidrome", Source: "0.66", Box: "0.65", Known: true, Cmp: -1}},
		install: func(context.Context) (release.Result, error) {
			if r.installs++; r.installs > 5 {
				t.Fatal("the run does not end")
			}
			var apps []string
			for _, inst := range r.instances() {
				apps = append(apps, inst.App)
			}
			if unmet := cat.Unmet(apps); len(unmet) > 0 {
				return release.Result{}, errors.New(strings.Join(unmet, "\n"))
			}
			step := late.Start(say.Op{Name: "s5n 0.10.0"})
			if len(r.broken()) > 0 || r.installs <= r.slow {
				step.Failed(errNotReady)
				return release.Result{}, errNotReady
			}
			step.Done("")
			return release.Result{Applied: true}, r.then
		},
		started: func(context.Context) ([]update.Broken, bool, error) {
			if r.readErr != nil && len(r.off) > 0 {
				return nil, false, r.readErr
			}
			broken := r.broken()
			return broken, len(broken) == 0 && r.installs <= r.slow, nil
		},
		turnOff: func(broken []update.Broken) ([]offApp, error) {
			off := planOff(cat, r.values(), broken, anyValues)
			if r.writeErr != nil {
				return off, r.writeErr
			}
			for _, o := range off {
				r.off = append(r.off, o.Name)
			}
			return off, nil
		},
	}
}

func TestAMigrationFinishesWithoutAnAppThatCannotStart(t *testing.T) {
	failed := errors.New("failed later")
	apps := []string{"navidrome", "plex", "sonarr", "sonarr-4k", "tautulli"}
	for _, c := range []struct {
		name     string
		run      startRun
		off      []string
		installs int
		err      error
		says     []string
	}{
		{name: "every app starts", run: startRun{on: apps}, installs: 1},
		{name: "a newer source", run: startRun{on: apps, bad: []string{"navidrome"}}, off: []string{"navidrome"}, installs: 2,
			says: []string{"couldn't start: s5n has 0.65, and its settings are from 0.66", "turn it on once s5n has 0.66 or newer", "$ sudo box install navidrome\n"}},
		{name: "an app another needs", run: startRun{on: apps, bad: []string{"plex"}}, off: []string{"plex", "tautulli"}, installs: 2,
			says: []string{"couldn't start: it crashed 3 times", "it needs plex, which couldn't start", "turn it on after plex", "$ sudo box install tautulli\n"}},
		{name: "one of two instances", run: startRun{on: apps, bad: []string{"sonarr-4k"}}, off: []string{"sonarr-4k"}, installs: 2,
			says: []string{"$ sudo box install sonarr --instance 4k\n"}},
		{name: "every app", run: startRun{on: apps, bad: apps}, installs: 1, err: errNotReady},
		{name: "nothing left but what needs it", run: startRun{on: []string{"plex", "tautulli"}, bad: []string{"plex"}}, installs: 1, err: errNotReady},
		{name: "a slow app", run: startRun{on: apps, slow: 1}, installs: 2},
		{name: "an app that stays slow", run: startRun{on: apps, slow: 4}, installs: 2, err: errNotReady},
		{name: "another failure", run: startRun{on: apps, then: failed}, installs: 1, err: failed},
		{name: "another failure after an app is off", run: startRun{on: apps, bad: []string{"navidrome"}, then: failed}, off: []string{"navidrome"}, installs: 2, err: failed,
			says: []string{"$ sudo box install navidrome\n"}},
		{name: "a failed read after an app is off", run: startRun{on: apps, bad: []string{"navidrome"}, then: failed, readErr: errors.New("no answer")}, off: []string{"navidrome"}, installs: 2, err: failed,
			says: []string{"$ sudo box install navidrome\n"}},
		{name: "values box cannot write", run: startRun{on: apps, bad: []string{"navidrome"}, writeErr: failed}, installs: 1, err: failed},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			_, err := c.run.steps(t, &out).run(t.Context())
			if !errors.Is(err, c.err) || (c.err == nil) != (err == nil) {
				t.Errorf("the run ended %v, want %v", err, c.err)
			}
			if !slices.Equal(c.run.off, c.off) || c.run.installs != c.installs {
				t.Errorf("turned off %v in %d installs, want %v in %d", c.run.off, c.run.installs, c.off, c.installs)
			}
			for _, want := range c.says {
				if strings.Count(out.String(), want) < 2 {
					t.Errorf("the screen does not say %q both when it happens and at the end:\n%s", want, out.String())
				}
			}
			if got, want := strings.Count(out.String(), "✗ s5n"), strings.Count(fmt.Sprint(err), errNotReady.Error()); err != c.run.writeErr && got != want {
				t.Errorf("the screen says the install failed %d times, want %d:\n%s", got, want, out.String())
			}
			if len(c.off) == 0 && strings.Contains(out.String(), "box install") {
				t.Errorf("the screen names an app that is on:\n%s", out.String())
			}
		})
	}
}

func TestAStoppedMigrationStillNamesTheAppsThatAreOff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var out bytes.Buffer
	run := startRun{on: []string{"navidrome", "plex"}, bad: []string{"navidrome"}}
	steps := run.steps(t, &out)
	install := steps.install
	steps.install = func(ctx context.Context) (release.Result, error) {
		if run.installs == 1 {
			cancel()
			return release.Result{}, ctx.Err()
		}
		return install(ctx)
	}
	if _, err := steps.run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("the run ended %v", err)
	}
	if strings.Count(out.String(), "$ sudo box install navidrome") != 2 {
		t.Errorf("a stopped run does not end with the app that is off:\n%s", out.String())
	}
}

func TestTurningOffKeepsAHealthyInstance(t *testing.T) {
	run := startRun{on: []string{"plex", "sonarr", "sonarr-4k", "radarr", "radarr-4k"}}
	running := seedbox.Instances(run.values())
	off := planOff(chartCatalog(t), run.values(), []update.Broken{{App: "plex"}, {App: "sonarr"}, {App: "radarr"}, {App: "radarr-4k"}}, anyValues)
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, []byte("apps:\n  sonarr:\n    enabled: true\n    run:\n      - sonarr\n      - sonarr-4k\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	doc, err := seedbox.LoadValues(values)
	if err != nil {
		t.Fatal(err)
	}
	editor := doc.Editor()
	if err := editor.SetAll(offEdits(running, off)); err != nil {
		t.Fatal(err)
	}
	got := string(editor.Bytes())
	for _, want := range []string{"sonarr:\n    enabled: true\n", "sonarr-4k", "plex:\n    enabled: false", "radarr:\n    enabled: false"} {
		if !strings.Contains(got, want) {
			t.Errorf("the values do not hold %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "- sonarr\n") {
		t.Errorf("the broken instance still runs:\n%s", got)
	}
}

func TestTurningOffLeavesValuesTheChartTakes(t *testing.T) {
	chart := repoChart(t)
	accepts, err := chart.Accepts("testbox")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, over string
		broken     []string
		off        map[string][]string
	}{
		{"a Seerr set up against Plex", "apps: {seerr: {instances: [{suffix: '', enabled: true, mediaServer: plex}]}}", []string{"plex"},
			map[string][]string{"plex": nil, "tautulli": {"plex"}, "seerr": {"plex"}}},
		{"Flood's own client", "apps: {flood: {client: deluge}}", []string{"deluge"}, map[string][]string{"deluge": nil, "flood": {"deluge"}}},
		{"both 4K Arrs", "", []string{"radarr-4k", "sonarr-4k"},
			map[string][]string{"radarr-4k": nil, "sonarr-4k": nil, "bazarr-4k": {"radarr-4k", "sonarr-4k"}}},
		{"an app nothing needs", "", []string{"navidrome"}, map[string][]string{"navidrome": nil}},
	} {
		t.Run(c.name, func(t *testing.T) {
			values := allAppsValues(t, c.over)
			if err := accepts(values); err != nil {
				t.Fatalf("the chart refuses the values before anything is off: %v", err)
			}
			var broken []update.Broken
			for _, name := range c.broken {
				broken = append(broken, update.Broken{App: name, Restarts: 3})
			}
			off := planOff(chartCatalog(t), values, broken, accepts)
			got := map[string][]string{}
			for _, o := range off {
				got[o.Name] = o.Needs
			}
			if !maps.EqualFunc(got, c.off, slices.Equal[[]string]) {
				t.Errorf("turned off %v, want %v", got, c.off)
			}
			if err := accepts(valuesWithout(values, off)); err != nil {
				t.Errorf("the chart refuses what is left: %v", err)
			}
		})
	}
}

func repoChart(t *testing.T) release.Chart {
	t.Helper()
	ch, err := loader.LoadDir("../../charts/s5n")
	if err != nil {
		t.Fatal(err)
	}
	path, err := chartutil.Save(ch, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return release.Chart{Ref: "test", Archive: archive}
}

func allAppsValues(t *testing.T, over string) map[string]any {
	t.Helper()
	defaults, err := loader.LoadDir("../../charts/s5n")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../charts/s5n/ci/all-apps-values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var all, changed map[string]any
	for _, doc := range []struct {
		raw []byte
		to  *map[string]any
	}{{raw, &all}, {[]byte(over), &changed}} {
		if err := yaml.Unmarshal(doc.raw, doc.to); err != nil {
			t.Fatal(err)
		}
	}
	values, err := chartvalues.CoalesceValues(defaults, chartvalues.MergeTables(changed, all))
	if err != nil {
		t.Fatal(err)
	}
	return values
}
