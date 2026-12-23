package main

// migrate_version_test.go proves a downgrade refuses before a run is built.

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes"

	"github.com/swizzin/s5n/internal/migrate/apply"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/say"
)

// downgradeVersions is the version column of a run over three apps: one the
// release moves forward, one it moves back, and one whose source version could
// not be read.
func downgradeVersions() []apply.AppVersion {
	return []apply.AppVersion{
		{App: "qui"},
		{App: "radarr", Source: "5.20.1", Box: "7.0.3", Known: true, Cmp: 1},
		{App: "sonarr", Source: "9.6", Box: "5.0", Known: true, Cmp: -1},
	}
}

// downgradeFixture is the summary the confirm is shown on a host that already has
// a box: the same three apps' rows, each with the column the refusal read.
func downgradeFixture() apply.Summary { return versionFixture(-1) }

// versionFixture is that summary with sonarr's direction set: -1 a downgrade, 1
// an upgrade. radarr always moves forward and qui's source version could not be
// read, so one summary carries all three cases.
func versionFixture(sonarrCmp int) apply.Summary {
	s := confirmFixture()
	for i := range s.Instances {
		switch s.Instances[i].App {
		case "sonarr":
			s.Instances[i].Version = apply.AppVersion{App: "sonarr", Source: "9.6", Box: "5.0", Known: true, Cmp: sonarrCmp}
			if sonarrCmp > 0 {
				s.Instances[i].Version = apply.AppVersion{App: "sonarr", Source: "4.0.14", Box: "5.0", Known: true, Cmp: sonarrCmp}
			}
		case "radarr":
			s.Instances[i].Version = apply.AppVersion{App: "radarr", Source: "5.20.1", Box: "7.0.3", Known: true, Cmp: 1}
		case "qui":
			s.Instances[i].Version = apply.AppVersion{App: "qui"}
		}
	}
	return s
}

// A downgrade on a host that already has a box refuses before the run is built: no
// grant is locked, nothing is staged, no release is rendered and apply.Run is never
// reached. The same holds for a rehearsal, whose first release is the lock.
func TestADowngradeRefusesBeforeABoxIsTouched(t *testing.T) {
	for _, rehearsal := range []bool{false, true} {
		name := "final"
		if rehearsal {
			name = "rehearsal"
		}
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			reached := ""
			steps := untouchedAdopt(&say.Plain{W: &out}, &reached)
			if rehearsal {
				steps.rehearse = func(context.Context, adoptRun, apply.Env, kubernetes.Interface) error {
					reached = "the rehearsal's release, which installs the locked box"
					return errors.New("a release was rendered")
				}
			}
			asked := false
			steps.gate = func() error {
				return refuseDowngradeUnlessApplied(&say.Plain{W: &out}, downgradeVersions(), false, downgradeSnapshot, func() (bool, error) {
					asked = true
					return false, nil
				})
			}
			err := steps.run(context.Background())
			if !errors.Is(err, errDowngrade) {
				t.Fatalf("the refusal is %v, want the downgrade's (reached %s)", err, reached)
			}
			if !say.ReportedBy(err) {
				t.Error("the refusal is not marked as already on screen, so it would be printed twice")
			}
			if !asked {
				t.Error("the run refused without asking whether this plan was already applied")
			}
			if reached != "" {
				t.Errorf("a downgrade reached %s", reached)
			}
			want := strings.Join([]string{
				"✗ sonarr         9.6 → 5.0",
				"                 s5n's version is older, so it may not start",
				"  $ box migrate apply \\",
				"      " + downgradeSnapshot + " --yolo",
				"· nothing has moved",
				"",
			}, "\n")
			if got := out.String(); got != want {
				t.Fatalf("the refusal:\n%s\nwant exactly:\n%s", got, want)
			}
		})
	}
}

// A plan an earlier run finished moves nothing, so its versions are not the run's to
// choose: it goes on and says it was already applied.
func TestAnAppliedPlanIsNotRefused(t *testing.T) {
	var out bytes.Buffer
	steps := appliedAdopt(&out, true)
	steps.gate = versionGate(&say.Plain{W: &out}, downgradeVersions(), false, true)
	if err := steps.run(context.Background()); err != nil {
		t.Fatalf("an already-applied plan was refused: %v\n%s", err, out.String())
	}
	printed := out.String()
	if !strings.Contains(printed, "s5n in s5n-alice: the plan is already applied") {
		t.Errorf("the run did not say the plan was already applied:\n%s", printed)
	}
	if strings.Contains(printed, "s5n's version is older, so it may not start") {
		t.Errorf("an applied plan carried the downgrade refusal:\n%s", printed)
	}
}

// --yolo is the answer to a downgrade, so the run does not even ask whether the plan
// was applied.
func TestYoloRunsADowngradeOnABox(t *testing.T) {
	var out bytes.Buffer
	asked := false
	steps := appliedAdopt(&out, false)
	steps.gate = func() error {
		return refuseDowngradeUnlessApplied(&say.Plain{W: &out}, downgradeVersions(), true, downgradeSnapshot, func() (bool, error) {
			asked = true
			return false, nil
		})
	}
	steps.apply = func(context.Context, adoptRun, apply.Env) (apply.Result, error) {
		return apply.Result{Moved: []string{"sonarr"}}, nil
	}
	if err := steps.run(context.Background()); err != nil {
		t.Fatalf("a --yolo run was refused: %v\n%s", err, out.String())
	}
	if asked {
		t.Error("a --yolo run asked the host whether the plan was applied")
	}
	if !strings.Contains(out.String(), "1 app") {
		t.Errorf("a --yolo run did not report what it moved:\n%s", out.String())
	}
}

// versionGate is the gate migrateApply builds: this run's version column, against a
// plan this box has or has not applied.
func versionGate(out say.Reporter, versions []apply.AppVersion, allow, applied bool) func() error {
	return func() error {
		return refuseDowngradeUnlessApplied(out, versions, allow, downgradeSnapshot, func() (bool, error) {
			return applied, nil
		})
	}
}

// appliedAdopt is a run whose box already has the plan: the three writes succeed and
// apply.Run answers Done, so a test reads only the gate and the lines.
func appliedAdopt(out *bytes.Buffer, done bool) adoptSteps {
	return adoptSteps{
		out: &say.Plain{W: out},
		prepare: func(context.Context) (adoptRun, error) {
			return adoptRun{namespace: "s5n-alice", kubeconfig: "/etc/s5n/kubeconfig", screen: confirmScreen{}}, nil
		},
		env: func(context.Context, adoptRun) (apply.Env, kubernetes.Interface, error) {
			return apply.Env{ConfigRoot: "/var/lib/s5n/config"}, nil, nil
		},
		apply: func(context.Context, adoptRun, apply.Env) (apply.Result, error) {
			return apply.Result{Done: done}, nil
		},
		handover: func(context.Context, adoptRun) error { return nil },
	}
}

// untouchedAdopt is the whole half of a run a refusal must not reach: every step fails
// the test by being called, and reached says which one was.
func untouchedAdopt(out say.Reporter, reached *string) adoptSteps {
	return adoptSteps{
		out: out,
		prepare: func(context.Context) (adoptRun, error) {
			*reached = "prepare, which locks the grant and reads the release"
			return adoptRun{}, errors.New("prepare was reached")
		},
		env: func(context.Context, adoptRun) (apply.Env, kubernetes.Interface, error) {
			*reached = "the environment, which stages every config"
			return apply.Env{}, nil, errors.New("the environment was reached")
		},
		apply: func(context.Context, adoptRun, apply.Env) (apply.Result, error) {
			*reached = "apply.Run, which moves the configs"
			return apply.Result{}, errors.New("apply.Run was reached")
		},
		handover: func(context.Context, adoptRun) error {
			*reached = "the handover, which applies the release"
			return errors.New("the handover was reached")
		},
	}
}

// downgradeSnapshot is the run's snapshot, as the refusal's command names it.
const downgradeSnapshot = "/var/lib/s5n/migrate/migrate-20261123T045038Z-final.tar.gz"

// untouchedSteps is the installer half of a run that must not get past the
// refusal: the pre-install pass (where the platform plan is decided) and the
// install (the platform layer, the box and the release) both fail the test by
// being called, and reached says which one was.
func untouchedSteps(t *testing.T, versions []apply.AppVersion, reached *string) migrateInstallSteps {
	t.Helper()
	return migrateInstallSteps{
		versions: versions,
		survey: func(context.Context) (apply.Summary, *platform.Plan, error) {
			*reached = "the pre-install pass, which decides the platform to install"
			return apply.Summary{}, nil, nil
		},
		install: func(context.Context) error {
			*reached = "the install, which is the platform layer and the box"
			return nil
		},
		lead: "nothing is installed yet: this run installs the platform layer, writes the box, and then moves the snapshot into it",
	}
}

func TestADowngradeRefusesBeforeAnythingMoves(t *testing.T) {
	var out bytes.Buffer
	reached := ""
	ask := &countingAsker{}
	screen := confirmScreen{Snapshot: "/var/lib/s5n/migrate/migrate-20261123T045038Z-final.tar.gz"}
	steps := untouchedSteps(t, downgradeVersions(), &reached)
	agreed, err := steps.beforeInstall(context.Background(), ask, askOptions{}, "s5n-alice", screen, &say.Plain{W: &out})
	if agreed != nil {
		t.Error("a refused run handed back a summary it never agreed to")
	}
	if !errors.Is(err, errDowngrade) {
		t.Fatalf("the refusal is %v, want the downgrade's", err)
	}
	if !say.ReportedBy(err) {
		t.Error("the refusal is not marked as already on screen, so it would be printed twice")
	}
	if reached != "" {
		t.Errorf("a downgrade reached %s", reached)
	}
	if len(ask.questions) != 0 {
		t.Error("a downgrade was still put to the operator as a question")
	}
	want := strings.Join([]string{
		"✗ sonarr         9.6 → 5.0",
		"                 s5n's version is older, so it may not start",
		"  $ box migrate apply \\",
		"      /var/lib/s5n/migrate/migrate-20261123T045038Z-final.tar.gz --yolo",
		"· nothing has moved",
		"",
	}, "\n")
	if got := out.String(); got != want {
		t.Fatalf("the refusal:\n%s\nwant exactly:\n%s", got, want)
	}
}

func TestADowngradeIsFoundFromThePlanAndTheChart(t *testing.T) {
	p := &plan.Plan{Apps: map[string]plan.App{
		"sonarr": {Image: "ghcr.io/example/sonarr:version-4.0.14.2939"},
		"radarr": {Image: "ghcr.io/example/radarr:version-2.0.0.1234"},
	}}
	images := func(app string) string {
		switch app {
		case "sonarr":
			return "ghcr.io/example/sonarr:5.0.0.3041@sha256:" + strings.Repeat("a", 64)
		case "radarr":
			return "ghcr.io/example/radarr:1.0.0"
		}
		return ""
	}
	versions := apply.Versions(p, []string{"radarr", "sonarr"}, images)
	if len(versions) != 2 {
		t.Fatalf("the column has %d rows, want one per planned app: %+v", len(versions), versions)
	}
	if got := versions[0]; got.App != "radarr" || !got.Downgrade() || got.Source != "2.0" || got.Box != "1.0" {
		t.Errorf("radarr's row is %+v, want 2.0 → 1.0 and a downgrade", got)
	}
	if got := versions[1]; got.App != "sonarr" || got.Downgrade() || got.Source != "4.0.14" || got.Box != "5.0" {
		t.Errorf("sonarr's row is %+v, want 4.0.14 → 5.0 and no downgrade", got)
	}
	// A chart with no image for the app is a `?`, not a refusal: box does not
	// stop a migration over a version it could not read.
	if got := apply.Versions(p, []string{"sonarr"}, func(string) string { return "" })[0]; got.Known || got.Cell() != "?" {
		t.Errorf("a row with no release image is %+v, want a question mark", got)
	}
	if got := apply.Downgrades(versions); len(got) != 1 || got[0].App != "radarr" {
		t.Errorf("the downgrades are %+v, want radarr's one row", got)
	}
}

func TestYoloRunsADowngradeWithARowForIt(t *testing.T) {
	var out bytes.Buffer
	ask := &countingAsker{}
	steps := untouchedSteps(t, downgradeVersions(), new(string))
	steps.survey = func(context.Context) (apply.Summary, *platform.Plan, error) {
		return downgradeFixture(), nil, nil
	}
	if _, err := steps.beforeInstall(context.Background(), ask, askOptions{AllowDowngrades: true}, "s5n-alice", confirmScreen{}, &say.Plain{W: &out}); err != nil {
		t.Fatalf("confirm: %v\n%s", err, out.String())
	}
	if len(ask.questions) != 1 {
		t.Fatalf("a --yolo run asked %d questions, want one", len(ask.questions))
	}
	if !strings.Contains(out.String(), "! sonarr          9.6 → 5.0 · s5n's version is older, so it may not start") {
		t.Errorf("the screen does not carry the downgrade as a row that needs a person:\n%s", out.String())
	}
	// An upgrade and an unreadable source version are not rows: one is the
	// normal direction and the other says nothing.
	if strings.Contains(out.String(), "! qui") || strings.Contains(out.String(), "! radarr  5.20.1") {
		t.Errorf("a row that needs nobody is in the needs-you block:\n%s", out.String())
	}
}

func TestAnUpgradeIsNotARefusal(t *testing.T) {
	versions := downgradeVersions()
	for i := range versions {
		if versions[i].App == "sonarr" {
			versions[i] = apply.AppVersion{App: "sonarr", Source: "4.0.14", Box: "5.0.0", Known: true, Cmp: 1}
		}
	}
	var out bytes.Buffer
	asked := 0
	steps := untouchedSteps(t, versions, new(string))
	steps.survey = func(context.Context) (apply.Summary, *platform.Plan, error) {
		asked++
		return versionFixture(1), nil, nil
	}
	if _, err := steps.beforeInstall(context.Background(), &countingAsker{}, askOptions{}, "s5n-alice", confirmScreen{}, &say.Plain{W: &out}); err != nil {
		t.Fatalf("an upgrade was refused: %v", err)
	}
	if asked != 1 {
		t.Errorf("the pre-install pass ran %d times, want once", asked)
	}
}
