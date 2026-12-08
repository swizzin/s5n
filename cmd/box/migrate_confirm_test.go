package main

// migrate_confirm_test.go proves a fresh install asks one question.

import (
	"bytes"
	"flag"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/migrate/apply"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

// countingAsker answers yes and remembers every question it was asked, and the
// default each carried.
type countingAsker struct {
	questions []string
	defaults  []bool
}

func (c *countingAsker) Ask(question string, def bool) (bool, error) {
	c.questions = append(c.questions, question)
	c.defaults = append(c.defaults, def)
	return true, nil
}

// installedPlatform is a plan with everything on it, as a fresh host gets.
func installedPlatform(t *testing.T) *platform.Plan {
	t.Helper()
	pins := release.Versions{
		Authelia:     "docker.io/example/authelia:1.0.0@sha256:" + strings.Repeat("d", 64),
		K0s:          "v9.8.0+k0s.1",
		EnvoyGateway: "1.9.3",
		MetalLB:      "0.16.1",
		CertManager:  "v1.21.3",
	}
	plan, err := platform.BuildPlan(pins, []bootstrap.ComponentResult{
		{Component: bootstrap.ComponentGatewayAPI, Action: "install", Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentLoadBalancer, Action: "install", Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentGateway, Action: "install", Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentCertManager, Action: "install", Mode: bootstrap.ModeAuto},
	}, "eg", "")
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	return &plan
}

// migratingSummary is what the confirm shows after the platform: one app with
// one rewrite, carried, and one data rename.
func migratingSummary() apply.Summary {
	return apply.Summary{
		Instances: []apply.InstanceSummary{{
			App:     "sonarr",
			Staged:  apply.Staged{App: "sonarr", Files: 12, Bytes: 5 << 20},
			Changes: []rewrite.Change{{File: "config.xml", Where: "UrlBase", What: "url base", Count: 1}},
			Enable:  true,
		}},
		Renames: []string{"Downloads to downloads"},
	}
}

func TestOneConfirmForTheWholeRun(t *testing.T) {
	var out bytes.Buffer
	ask := &countingAsker{}
	confirm := migrateConfirm(&say.Plain{W: &out}, ask, "s5n-alice", askOptions{}, installedPlatform(t), confirmLead(true), confirmScreen{})

	ok, err := confirm(migratingSummary())
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if !ok {
		t.Fatal("the one question was answered no")
	}
	if len(ask.questions) != 1 {
		t.Fatalf("the run asked %d questions (%v), want one", len(ask.questions), ask.questions)
	}
	if want := "install, then move these 1 app in?"; ask.questions[0] != want {
		t.Errorf("question = %q, want %q", ask.questions[0], want)
	}
	// The fresh host's run exists for this decision, so a bare enter installs.
	if !ask.defaults[0] {
		t.Error("the fresh host's question defaults to no, and that is the one decision the run exists for")
	}
	printed := out.String()
	// The screen says the run has not written anything yet, before it shows
	// what the yes installs.
	lead := strings.Index(printed, "nothing is installed yet")
	if lead < 0 {
		t.Fatalf("the confirm does not say the run has installed nothing yet:\n%s", printed)
	}
	planAt := strings.Index(printed, "platform:")
	migrationAt := strings.Index(printed, "apps      carries  changes\n")
	if planAt < 0 {
		t.Fatalf("the one confirm does not show the platform plan:\n%s", printed)
	}
	if migrationAt < 0 {
		t.Fatalf("the one confirm does not show the migration:\n%s", printed)
	}
	if lead > planAt || planAt > migrationAt {
		t.Fatalf("the platform plan is not shown first, after the lead line:\n%s", printed)
	}
	// The platform block is the folded plan bootstrap prints, not the detailed
	// one: what the run installs is one line, and the components' sub-steps stay
	// in the screen after the install and in the log.
	if !strings.Contains(printed, "  + cert-manager v1.21.3 · Envoy Gateway 1.9.3 · MetalLB 0.16.1 · admission policies\n") {
		t.Errorf("the platform block is not the folded plan:\n%s", printed)
	}
	for _, detailed := range []string{"ClusterIssuers", "IPAddressPool", "the s5n Gateway and its path policy"} {
		if strings.Contains(printed, detailed) {
			t.Errorf("the platform block carries a sub-step (%q), which the folded plan folds away:\n%s", detailed, printed)
		}
	}
	// The old two-question transcript is gone: nothing prints a platform plan
	// heading outside the confirm, and no summary line is cut off by it.
	if strings.Contains(printed, "platform plan:") {
		t.Errorf("the platform plan is printed with its own heading, which is the block the confirm replaced:\n%s", printed)
	}
	if !strings.Contains(printed, "sonarr") || !strings.Contains(printed, "Downloads → downloads") {
		t.Errorf("the migration summary did not reach the one confirm:\n%s", printed)
	}
}

func TestTheOneConfirmWithoutAPlatform(t *testing.T) {
	var out bytes.Buffer
	ask := &countingAsker{}
	confirm := migrateConfirm(&say.Plain{W: &out}, ask, "seedbox", askOptions{}, nil, "", confirmScreen{})

	if _, err := confirm(migratingSummary()); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if len(ask.questions) != 1 {
		t.Fatalf("the run asked %d questions (%v), want one", len(ask.questions), ask.questions)
	}
	// A question that changes a box already serving defaults to no.
	if ask.defaults[0] {
		t.Error("the question on a host with a box defaults to yes")
	}
	if strings.Contains(out.String(), "platform:") {
		t.Errorf("a run that installed no platform shows a platform block:\n%s", out.String())
	}
	if strings.Contains(out.String(), "nothing is installed yet") {
		t.Errorf("a run that installed nothing says it is about to install something:\n%s", out.String())
	}
}

func TestTheAgreedSummaryIsNotAskedAgain(t *testing.T) {
	agreed := apply.Summary{
		Instances: []apply.InstanceSummary{
			{App: "plex", Staged: apply.Staged{App: "plex", Files: 7, Bytes: 2 << 20}, Deferred: "its databases are checked once Plex's image runs", Enable: true},
			{App: "sonarr", Staged: apply.Staged{App: "sonarr", Files: 12, Bytes: 5 << 20}, Enable: true},
		},
	}
	// What the run after the install shows: Plex's check has run, and it found
	// paths; nothing else moved.
	now := agreed
	now.Instances = append([]apply.InstanceSummary(nil), agreed.Instances...)
	for i := range now.Instances {
		if now.Instances[i].App != "plex" {
			continue
		}
		now.Instances[i].Deferred = ""
		now.Instances[i].Changes = []rewrite.Change{{File: "library.db", Where: "section_locations.root_path", What: "path", Count: 8264}}
	}

	var out bytes.Buffer
	ok, err := migrateAgreed(&say.Plain{W: &out}, agreed)(now)
	if err != nil {
		t.Fatalf("the run after the install was refused: %v", err)
	}
	if !ok {
		t.Fatal("the run after the install answered no")
	}
	printed := out.String()
	if !strings.Contains(printed, "checked after the install") || !strings.Contains(printed, "8,264 paths") {
		t.Errorf("the row the question deferred is not filled in after the check:\n%s", printed)
	}
	// No question: this confirmer is not given one, and a run that asked again
	// would have to be. What it must not do is print a second summary.
	if strings.Contains(printed, "move these into") {
		t.Errorf("the run asked the question it had already been answered:\n%s", printed)
	}

	// One rewrite more anywhere else, and the run stops rather than doing what
	// nobody was shown.
	differed := now
	differed.Instances = append([]apply.InstanceSummary(nil), now.Instances...)
	for i := range differed.Instances {
		if differed.Instances[i].App != "sonarr" {
			continue
		}
		differed.Instances[i].Changes = []rewrite.Change{{File: "config.xml", Where: "UrlBase", What: "url base", Count: 1}}
	}
	if ok, err := migrateAgreed(&say.Plain{W: &bytes.Buffer{}}, agreed)(differed); err == nil || ok {
		t.Fatalf("a run that would do more than it showed was allowed: ok=%v err=%v", ok, err)
	} else if !strings.Contains(err.Error(), "nothing of the snapshot has been moved") {
		t.Errorf("the refusal does not say what state the host is in: %v", err)
	}
}

func TestTheMigrateQuestionsShowTheirDefault(t *testing.T) {
	for _, tc := range []struct {
		name string
		plat *platform.Plan
		opts askOptions
		want bool
		hint string
	}{
		{name: "a fresh host", plat: installedPlatform(t), want: true, hint: "[Y/n]"},
		{name: "a box already serving", want: false, hint: "[y/N]"},
		{name: "a rehearsal", opts: askOptions{Rehearsal: true}, want: false, hint: "[y/N]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			// A bare enter, which is the default the prompt shows.
			ask := &say.Plain{W: &out, In: strings.NewReader("\n")}
			got, err := migrateConfirm(&say.Plain{W: &out}, ask, "s5n-alice", tc.opts, tc.plat, "", confirmScreen{})(migratingSummary())
			if err != nil {
				t.Fatalf("confirm: %v\n%s", err, out.String())
			}
			if got != tc.want {
				t.Errorf("a bare enter answered %v, want %v: %s", got, tc.want, out.String())
			}
			if !strings.Contains(out.String(), tc.hint+" ") {
				t.Errorf("the prompt does not show %s:\n%s", tc.hint, out.String())
			}
		})
	}
}

func TestTheQuestionNamesOnlyWhatThisRunInstalls(t *testing.T) {
	if got := confirmLead(true); !strings.Contains(got, "installs the cluster and the platform layer") {
		t.Errorf("a clean host's lead says %q, want it to name the cluster", got)
	}
	if got := confirmLead(false); strings.Contains(got, "cluster") {
		t.Errorf("a host that already has a cluster is promised one: %q", got)
	} else if !strings.Contains(got, "installs the platform layer") {
		t.Errorf("the lead says %q, want it to name what this run does install", got)
	}
	for _, installs := range []bool{true, false} {
		if !strings.HasPrefix(confirmLead(installs), "nothing is installed yet") {
			t.Errorf("the lead does not say the run has written anything yet: %q", confirmLead(installs))
		}
	}
}

func TestAHostWithABoxAsksInsideTheRun(t *testing.T) {
	grant, values := "/etc/s5n/seedboxes/root.yaml", "/root/.config/box/values.yaml"
	o := &migrateApplyFlags{applyFlags: &applyFlags{grantPath: &grant, valuesPath: &values, yes: new(bool)}, details: new(bool)}
	// No terminal and no --yes: the asking form refuses rather than answering.
	ask := migrateAnswer(&say.Plain{W: &bytes.Buffer{}}, o, "seedbox", false, nil, confirmScreen{})
	if _, err := ask(migratingSummary()); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("a host with a box did not ask: %v", err)
	}
	// A run that agreed before installing does not.
	agreed := migratingSummary()
	ask = migrateAnswer(&say.Plain{W: &bytes.Buffer{}}, o, "seedbox", false, &agreed, confirmScreen{})
	if ok, err := ask(agreed); err != nil || !ok {
		t.Fatalf("a run that already agreed asked again: %v %v", ok, err)
	}
}

func TestTheMigratingInitCannotAskItsOwnRelease(t *testing.T) {
	if _, ok := initApplyConfirmer(true, &say.Plain{W: &bytes.Buffer{}}, false).(answered); !ok {
		t.Fatal("a migrating init kept its own release question, so a guided migrate asks twice")
	}
	if _, ok := initApplyConfirmer(false, &say.Plain{W: &bytes.Buffer{}}, true).(answered); ok {
		t.Fatal("a plain `box configure --yes` was handed the migration's already-answered confirmer")
	}
}

func TestEveryPathThatBuildsTheApplyFlagsHasTheDetailsSwitch(t *testing.T) {
	fs := flag.NewFlagSet("cutover apply", flag.ContinueOnError)
	kubeconfig := ""
	o := addCutoverApplyFlags(fs, &kubeconfig)
	if o.details == nil {
		t.Fatal("the cutover's apply flags have no --details switch, so its confirm dereferences nil")
	}
	if *o.details {
		t.Error("--details is on by default")
	}
}
