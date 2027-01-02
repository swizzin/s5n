package main

// migrate_install_test.go proves the four answers a fresh install needs.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/archive"
	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/migrate/bundle"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/say"
)

// planWithData is the plan a cutover writes: one app, a data root, and the
// owner the source's files belonged to.
func planWithData() *plan.Plan {
	return &plan.Plan{
		Version: plan.Version,
		Source:  &plan.Source{Host: "media-host", Taken: "2026-11-17T09:00:00Z", Owner: &plan.Owner{UID: 1000, GID: 1000}, Kinds: []string{"kubernetes"}},
		Data:    []plan.Data{{Root: "/srv/library", Downloads: "Downloads", Media: "media"}},
		Apps: map[string]plan.App{
			"sonarr": {Kind: "kubernetes", Source: "sonarr", Config: "/srv/apps/sonarr", Namespace: "media"},
		},
	}
}

// installFlagSet is the four answers a plan cannot hold, all empty: each test
// fills what it is about. The two files are the ones a run already has.
func installFlagSet(t *testing.T) (*migrateApplyFlags, *installFlags) {
	t.Helper()
	ns := "seedbox"
	grant, values := "/etc/s5n/seedboxes/root.yaml", "/root/.config/box/values.yaml"
	o := &migrateApplyFlags{applyFlags: &applyFlags{grantPath: &grant, valuesPath: &values}}
	return o, &installFlags{domain: new(string), login: new(string), password: new(string), configPath: new(string), namespace: &ns}
}

func TestInstallAnswersComeFromThePlan(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.domain = "box.example.com"
	*inst.login = "someone"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	got, err := installAnswers(o, inst, planWithData(), false)
	if err != nil {
		t.Fatalf("installAnswers: %v", err)
	}
	joined := strings.Join(got, " ")
	// The apps go in off, and the migration switches on what it moved: an app
	// started before its config is moved would run on an empty one.
	for _, want := range []string{
		"--apps none",
		"--namespace seedbox",
		"--data-path /srv/library",
		"--config-path /srv/config",
		"--domain box.example.com",
		"--login someone",
		"--password-file /run/password",
		"--puid 1000",
		"--pgid 1000",
		"--grant /etc/s5n/seedboxes/root.yaml",
		"--values /root/.config/box/values.yaml",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("the answers do not carry %q: %v", want, got)
		}
	}
}

func TestInstallAnswersCarryExtraMounts(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.domain = "box.example.com"
	*inst.login = "someone"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	p := planWithData()
	p.Data = append(p.Data, plan.Data{Root: "/mnt/disk2", Mount: "disk2"})
	got, err := installAnswers(o, inst, p, false)
	if err != nil {
		t.Fatalf("installAnswers: %v", err)
	}
	joined := strings.Join(got, " ")
	for _, want := range []string{"--mount disk2=/mnt/disk2", "--data-path /srv/library"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the answers do not carry %q: %v", want, got)
		}
	}
}

func TestInstallAnswersRefuseEveryMissingOneByName(t *testing.T) {
	o, inst := installFlagSet(t)
	_, err := installAnswers(o, inst, planWithData(), false)
	if err == nil {
		t.Fatal("an install with no domain, login, password or config path was accepted")
	}
	// All of them at once: a refusal one per run is four runs to find out.
	for _, want := range []string{"--domain", "--login", "--password-file", "--config-path"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
	if !strings.Contains(err.Error(), "no box") {
		t.Errorf("the refusal does not say why it is asking: %v", err)
	}
}

func TestInstallAnswersLeaveTheNamespaceToTheLogin(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.domain = "box.example.com"
	*inst.login = "alice"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	empty := ""
	inst.namespace = &empty
	got, err := installAnswers(o, inst, planWithData(), false)
	if err != nil {
		t.Fatalf("installAnswers: %v", err)
	}
	for _, arg := range got {
		if arg == "--namespace" {
			t.Fatalf("the answers name a namespace box was not given: %v", got)
		}
	}
}

func TestInstallAnswersRefuseALoginThatCannotBeASeedbox(t *testing.T) {
	for _, login := range []string{"system", "gateway", "alice@example.com"} {
		t.Run(login, func(t *testing.T) {
			o, inst := installFlagSet(t)
			*inst.domain = "box.example.com"
			*inst.namespace = "" // no --box-namespace: the login names it
			*inst.login = login
			*inst.password = "/run/password"
			*inst.configPath = "/srv/config"
			_, err := installAnswers(o, inst, planWithData(), false)
			if err == nil {
				t.Fatalf("login %q was accepted", login)
			}
			if !strings.Contains(err.Error(), login) {
				t.Errorf("the refusal does not name %q: %v", login, err)
			}
		})
	}
}

func TestInstallAnswersTakeAnyLoginWithAnExplicitNamespace(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.domain = "box.example.com"
	*inst.namespace = "s5n-alice"
	*inst.login = "Alice.B"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	if _, err := installAnswers(o, inst, planWithData(), false); err != nil {
		t.Fatalf("login Alice.B with --box-namespace was refused: %v", err)
	}
}

func TestInstallAnswersNeedADataRoot(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.domain = "box.example.com"
	*inst.login = "someone"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	p := planWithData()
	p.Data = nil
	_, err := installAnswers(o, inst, p, false)
	if err == nil || !strings.Contains(err.Error(), "data root") {
		t.Fatalf("a plan with no data root was accepted with %v", err)
	}
}

func TestInstallAnswersLeaveTheOwnerToHostFoundations(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.domain = "box.example.com"
	*inst.login = "someone"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	p := planWithData()
	p.Source = nil
	got, err := installAnswers(o, inst, p, false)
	if err != nil {
		t.Fatalf("installAnswers: %v", err)
	}
	for _, arg := range got {
		if arg == "--puid" || arg == "--pgid" {
			t.Errorf("the answers name an owner the plan did not: %v", got)
		}
	}
}

func TestMigrationInitTellsInitTheAppsAreComing(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.domain = "box.example.com"
	*inst.login = "someone"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	inst.record = new(string)
	answers, err := installAnswers(o, inst, planWithData(), false)
	if err != nil {
		t.Fatalf("installAnswers: %v", err)
	}
	charts := &chartRelease{}
	flags, err := migrationInit(inst, charts, answers, nil, nil)
	if err != nil {
		t.Fatalf("migrationInit: %v", err)
	}
	if !flags.adopting {
		t.Error("the migrating configure was not told the apps are coming, so it would say nothing runs yet")
	}
	if *flags.apps != "none" {
		t.Errorf("apps = %q, want none: the migration switches on what it moved", *flags.apps)
	}
	if *flags.domain != "box.example.com" || *flags.configPath != "/srv/config" {
		t.Errorf("the plan's answers did not reach configure: domain %q, config %q", *flags.domain, *flags.configPath)
	}
	if flags.charts != charts {
		t.Error("the migrating configure would pull its own chart, and this run already loaded one")
	}
	// A bare init is not adopting into anything: `box configure` with every app off
	// keeps its line.
	var bare initFlags
	if bare.adopting {
		t.Error("a bare configure would say nothing about an empty box")
	}
	// An answer init's own flags cannot read is still the installer's refusal,
	// and it names what it was trying to do.
	if _, err := migrationInit(inst, charts, []string{"--no-such-flag"}, nil, nil); err == nil {
		t.Fatal("an answer configure has no flag for was accepted")
	} else if !strings.Contains(err.Error(), "configure's flags") {
		t.Errorf("the refusal = %v, want it to say the plan does not read as configure's flags", err)
	}
}

func TestInstallAnswersTakeThePlansOwnerOrNone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		owner *plan.Owner
		want  []string
		not   []string
	}{
		{name: "an owner in the plan", owner: &plan.Owner{UID: 1000, GID: 1000}, want: []string{"--puid 1000", "--pgid 1000"}},
		{name: "no owner in the plan", owner: nil, not: []string{"--puid", "--pgid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, inst := installFlagSet(t)
			*inst.domain = "box.example.com"
			*inst.login = "someone"
			*inst.password = "/run/password"
			*inst.configPath = "/srv/config"
			p := planWithData()
			p.Source.Owner = tc.owner
			got, err := installAnswers(o, inst, p, false)
			if err != nil {
				t.Fatalf("installAnswers: %v", err)
			}
			joined := strings.Join(got, " ")
			for _, want := range tc.want {
				if !strings.Contains(joined, want) {
					t.Errorf("the answers do not carry %q: %v", want, got)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(joined, not) {
					t.Errorf("the answers carry %q, and the plan names no owner: %v", not, got)
				}
			}
		})
	}
}

// A plan's root id is refused before bootstrap naming the plan: migrate install
// has no --puid/--pgid, so init's refusal would name flags nobody can pass.
func TestInstallAnswersRefuseARootOwner(t *testing.T) {
	for _, owner := range []plan.Owner{{UID: 1000, GID: 0}, {UID: 0, GID: 1000}} {
		o, inst := installFlagSet(t)
		*inst.domain = "box.example.com"
		*inst.login = "someone"
		*inst.password = "/run/password"
		*inst.configPath = "/srv/config"
		p := planWithData()
		p.Source.Owner = &owner
		_, err := installAnswers(o, inst, p, false)
		want := fmt.Sprintf("the plan's source.owner is %d:%d, and the apps do not run as root", owner.UID, owner.GID)
		if err == nil || err.Error() != want {
			t.Errorf("owner %d:%d: refusal = %v, want %q", owner.UID, owner.GID, err, want)
		}
	}
}

func TestInstallAnswersAskOnlyWhatTheRunLacks(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.login = "someone"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	got, err := installAnswers(o, inst, planWithData(), true)
	if err != nil {
		t.Fatalf("a guided run with two answers left for configure was refused: %v", err)
	}
	joined := strings.Join(got, " ")
	for _, want := range []string{"--login someone", "--password-file /run/password", "--config-path /srv/config"} {
		if !strings.Contains(joined, want) {
			t.Errorf("the answers do not carry %q: %v", want, got)
		}
	}
	if strings.Contains(joined, "--domain") {
		t.Errorf("the answers carry a --domain this run was not given, so configure would not ask for it: %v", got)
	}
}

func TestInstallAnswersRefuseAPlanWithNoDataRootEvenGuided(t *testing.T) {
	o, inst := installFlagSet(t)
	p := planWithData()
	p.Data = nil
	_, err := installAnswers(o, inst, p, true)
	if err == nil || !strings.Contains(err.Error(), "data root") {
		t.Fatalf("a guided run accepted a plan with no data root: %v", err)
	}
}

func TestInstallTargetNamesTheBoxTheFlagsDecide(t *testing.T) {
	_, inst := installFlagSet(t)
	if got := installTarget(inst); got != "seedbox" {
		t.Errorf("with --box-namespace, the target is %q, want seedbox", got)
	}
	inst.namespace = new(string)
	*inst.login = "alice"
	if got := installTarget(inst); got != "s5n-alice" {
		t.Errorf("with --login alice, the target is %q, want the namespace it names", got)
	}
	if got := confirmTarget(installTarget(inst)); got != "s5n-alice" {
		t.Errorf("the question names %q, want s5n-alice", got)
	}
	*inst.login = ""
	if got := installTarget(inst); got != "" {
		t.Errorf("with no login, the target is %q, and configure has not chosen a namespace", got)
	}
	if got := confirmTarget(installTarget(inst)); got != "this box" {
		t.Errorf("the question with no namespace reads %q, want it to name the box it is about", got)
	}
}

func TestTheInstallerSchedulesTheTimerLast(t *testing.T) {
	var order, got []string
	fin := installFinish{
		adopt: func(context.Context) error {
			order = append(order, "install")
			return nil
		},
		schedule: func(_ context.Context, unitDir, record, grant, values string, _ say.Reporter) ([]say.Row, []say.Row) {
			order = append(order, "timer")
			got = []string{unitDir, record, grant, values}
			return nil, nil
		},
	}
	o, inst := installFlagSet(t)
	inst.unitDir = "/run/units"
	inst.record = new(string)
	*inst.record = "/etc/s5n/cluster.yaml"
	iflg := &initFlags{grantPath: o.grantPath, valuesPath: o.valuesPath}
	if err := fin.run(context.Background(), inst, iflg, o, &say.Plain{W: &bytes.Buffer{}}); err != nil {
		t.Fatalf("the install's last step: %v", err)
	}
	if want := "install timer"; strings.Join(order, " ") != want {
		t.Errorf("the install went %q, want %q: the timer is last, as bootstrap's is", strings.Join(order, " "), want)
	}
	// The three files are the ones this run installed from, and the directory is
	// the one --unit-dir named: the timer has to update the box it was given, not
	// a default one.
	want := []string{"/run/units", "/etc/s5n/cluster.yaml", *o.grantPath, *o.valuesPath}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the timer was scheduled for %v, want the run's own %v", got, want)
	}

	// The same step with an install that stopped: an error comes back as it is,
	// and nothing is scheduled.
	order = nil
	stopped := errors.New("the release never became healthy")
	failed := installFinish{
		adopt: func(context.Context) error {
			order = append(order, "install")
			return stopped
		},
		schedule: func(context.Context, string, string, string, string, say.Reporter) ([]say.Row, []say.Row) {
			order = append(order, "timer")
			return nil, nil
		},
	}
	err := failed.run(context.Background(), inst, iflg, o, &say.Plain{W: &bytes.Buffer{}})
	if !errors.Is(err, stopped) {
		t.Fatalf("a failed install = %v, want the install's own error", err)
	}
	if want := "install"; strings.Join(order, " ") != want {
		t.Errorf("a box that never finished went %q, want %q: it must not be on a schedule", strings.Join(order, " "), want)
	}
}

func TestTheInstallerHandsTheMovedPathsBack(t *testing.T) {
	o, inst := installFlagSet(t)
	inst.record = new(string)
	*inst.record = "/etc/s5n/cluster.yaml"
	movedGrant, movedValues := "/etc/s5n/seedboxes/someone.yaml", "/home/someone/.config/s5n/values.yaml"
	iflg := &initFlags{grantPath: new(string), valuesPath: new(string)}
	*iflg.grantPath, *iflg.valuesPath = *o.grantPath, *o.valuesPath
	fin := installFinish{
		adopt: func(context.Context) error {
			*iflg.grantPath, *iflg.valuesPath = movedGrant, movedValues
			return nil
		},
		schedule: func(context.Context, string, string, string, string, say.Reporter) ([]say.Row, []say.Row) {
			return nil, nil
		},
	}
	if err := fin.run(context.Background(), inst, iflg, o, &say.Plain{W: &bytes.Buffer{}}); err != nil {
		t.Fatalf("the install's last step: %v", err)
	}
	if *o.grantPath != movedGrant || *o.valuesPath != movedValues {
		t.Fatalf("migrate apply paths = %q, %q, want moved %q, %q", *o.grantPath, *o.valuesPath, movedGrant, movedValues)
	}
}

// planWithQbittorrent is planWithData plus the app whose peer port the install
// has to decide: the migration switches it on after the configs are in place.
func planWithQbittorrent() *plan.Plan {
	p := planWithData()
	p.Apps["qbittorrent"] = plan.App{Kind: "kubernetes", Source: "qbittorrent", Config: "/srv/apps/qbittorrent", Namespace: "media"}
	return p
}

// chartCatalog is the chart's catalog, which names the node ports a migration
// keys its source ports by.
func chartCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.Load(filepath.Join("..", "..", "charts", "s5n"))
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	return cat
}

func TestMigrationInitTellsInitWhatThePlanWillSwitchOn(t *testing.T) {
	o, inst := installFlagSet(t)
	*inst.domain = "box.example.com"
	*inst.login = "someone"
	*inst.password = "/run/password"
	*inst.configPath = "/srv/config"
	inst.record = new(string)
	answers, err := installAnswers(o, inst, planWithQbittorrent(), false)
	if err != nil {
		t.Fatalf("installAnswers: %v", err)
	}
	ports := map[string]int{"apps.qbittorrent.torrent.port": 30047, "apps.syncthing.sync.port": 22000}
	flags, err := migrationInit(inst, &chartRelease{}, answers, []string{"qbittorrent", "syncthing"}, ports)
	if err != nil {
		t.Fatalf("migrationInit: %v", err)
	}
	if *flags.apps != "none" {
		t.Errorf("apps = %q, want none", *flags.apps)
	}
	if got := strings.Join(flags.switchesOn, ","); got != "qbittorrent,syncthing" {
		t.Errorf("the apps the plan switches on = %q, want qbittorrent and syncthing", got)
	}
	if !reflect.DeepEqual(flags.sourcePorts, ports) {
		t.Errorf("the source's peer ports = %v, want %v", flags.sourcePorts, ports)
	}
}

// The two apps a peer dials keep the port the source announced; the snapshot is
// the only place it can be read, since a migration from another host has only
// the copy.
func TestSourcePortsReadsTheSnapshotsPeerPorts(t *testing.T) {
	dir := t.TempDir()
	opened := &bundle.Opened{Dir: dir, Configs: map[string]string{}}
	for _, instance := range []string{"sonarr", "qbittorrent", "syncthing"} {
		at := filepath.Join(dir, archive.ConfigPrefix, instance)
		opened.Configs[instance] = at
		if err := os.MkdirAll(at, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	qbitConf := filepath.Join(opened.Configs["qbittorrent"], "qBittorrent", "qBittorrent.conf")
	if err := os.MkdirAll(filepath.Dir(qbitConf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(qbitConf, []byte("[BitTorrent]\nSession\\Port=30047\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	syncthingConf := filepath.Join(opened.Configs["syncthing"], "config.xml")
	if err := os.WriteFile(syncthingConf, []byte(`<configuration version="52"><options><listenAddress>tcp://0.0.0.0:22100</listenAddress><listenAddress>quic://0.0.0.0:22100</listenAddress></options></configuration>`), 0o600); err != nil {
		t.Fatal(err)
	}

	p := planWithQbittorrent()
	p.Apps["syncthing"] = plan.App{Kind: "kubernetes", Source: "syncthing", Config: "/srv/apps/syncthing", Namespace: "media"}
	want := map[string]int{"apps.qbittorrent.torrent.port": 30047, "apps.syncthing.sync.port": 22100}
	if got := sourcePorts(p, opened, chartCatalog(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("source ports = %v, want %v", got, want)
	}
	// A plan without those apps has no peer port to keep, and a snapshot with no
	// config for one says nothing rather than guessing.
	if got := sourcePorts(planWithData(), opened, chartCatalog(t)); got != nil {
		t.Errorf("source ports without a peer app = %v, want none", got)
	}
	if got := sourcePorts(p, &bundle.Opened{Dir: dir, Configs: map[string]string{}}, chartCatalog(t)); got != nil {
		t.Errorf("source ports with no config in the snapshot = %v, want none", got)
	}
}

// rTorrent's peers learn the first port of the range its rc announced, so a migration
// keeps that number and configure picks one only for an rc that named none.
func TestSourcePortsReadsTheRtorrentRange(t *testing.T) {
	dir := t.TempDir()
	opened := &bundle.Opened{Dir: dir, Configs: map[string]string{}}
	at := filepath.Join(dir, archive.ConfigPrefix, "rtorrent")
	opened.Configs["rtorrent"] = at
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(at, "rtorrent.rc"), []byte("network.listen.port.range.set = 30042-30051\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := planWithData()
	p.Apps["rtorrent"] = plan.App{Kind: "kubernetes", Source: "rtorrent", Config: "/srv/apps/rtorrent"}

	got := sourcePorts(p, opened, chartCatalog(t))
	want := map[string]int{"apps.rtorrent.torrent.port": 30042}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("source ports = %v, want %v", got, want)
	}
}

// A listen address of "default" is Syncthing's own 22000, and the first address
// with a port is the one peers dial.
func TestSyncthingSyncPort(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
		want   int
		wantOK bool
	}{
		{name: "a tcp address", config: `<configuration><options><listenAddress>tcp://0.0.0.0:22100</listenAddress></options></configuration>`, want: 22100, wantOK: true},
		{name: "the default", config: `<configuration><options><listenAddress>default</listenAddress></options></configuration>`, want: 22000, wantOK: true},
		{name: "a relay first, then tcp", config: `<configuration><options><listenAddress>dynamic+https://relays.example.com/endpoint</listenAddress><listenAddress>tcp://:22200</listenAddress></options></configuration>`, want: 22200, wantOK: true},
		{name: "no listen address", config: `<configuration><options></options></configuration>`, want: 0, wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.xml"), []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			got, ok := syncthingSyncPort(dir)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("syncthingSyncPort = %d, %v; want %d, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// A source's port reaches init under the key the catalog declares: a migration
// never spells a values path of its own.
func TestSourcePortsKeysTheSourcePortByTheCatalog(t *testing.T) {
	cat := chartCatalog(t)
	dir := t.TempDir()
	opened := &bundle.Opened{Dir: dir, Configs: map[string]string{}}
	for _, instance := range []string{"qbittorrent", "syncthing"} {
		at := filepath.Join(dir, archive.ConfigPrefix, instance)
		opened.Configs[instance] = at
		if err := os.MkdirAll(at, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(opened.Configs["qbittorrent"], "qBittorrent"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opened.Configs["qbittorrent"], "qBittorrent", "qBittorrent.conf"), []byte("[BitTorrent]\nSession\\Port=30047\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opened.Configs["syncthing"], "config.xml"), []byte(`<configuration><options><listenAddress>tcp://0.0.0.0:22000</listenAddress></options></configuration>`), 0o600); err != nil {
		t.Fatal(err)
	}
	p := planWithQbittorrent()
	p.Apps["syncthing"] = plan.App{Kind: "kubernetes", Source: "syncthing", Config: "/srv/apps/syncthing"}

	got := sourcePorts(p, opened, cat)
	want := map[string]int{"apps.qbittorrent.torrent.port": 30047, "apps.syncthing.sync.port": 22000}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("source ports = %v, want %v", got, want)
	}
}
