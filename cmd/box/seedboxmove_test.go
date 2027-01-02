package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/selfupdate"
)

type moveHarness struct {
	t        *testing.T
	dir      string
	home     string
	oldGrant string
	newGrant string
	oldVals  string
	newVals  string
	unitDir  string
	reloads  int
}

func newMoveHarness(t *testing.T) *moveHarness {
	t.Helper()
	dir := t.TempDir()
	h := &moveHarness{
		t:        t,
		dir:      dir,
		home:     filepath.Join(dir, "home"),
		oldGrant: filepath.Join(dir, "seedboxes", "root.yaml"),
		newGrant: filepath.Join(dir, "seedboxes", "alice.yaml"),
		oldVals:  filepath.Join(dir, "home", ".config", "box", "values.yaml"),
		newVals:  filepath.Join(dir, "home", ".config", "s5n", "values.yaml"),
		unitDir:  filepath.Join(dir, "units"),
	}
	for _, d := range []string{filepath.Dir(h.oldGrant), h.home, filepath.Dir(h.oldVals), h.unitDir, filepath.Dir(h.newVals)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	grant := "login: alice\nnamespace: alice\ngateway:\n  host: box.example.com\nallow: [all]\nglobal:\n  puid: 1000\n  pgid: 1000\nstorage:\n  data:\n    path: /srv/s5n/data\n  config:\n    path: /srv/s5n/config\n"
	if err := os.WriteFile(h.oldGrant, []byte(grant), 0o600); err != nil {
		t.Fatal(err)
	}
	oldGrantDir, oldOwnerOld := moveGrantDir, moveOwnerOldValues
	moveGrantDir = filepath.Dir(h.oldGrant)
	moveOwnerOldValues = func(string) string { return h.oldVals }
	oldUnits := moveUnits
	moveUnits = func() hostconf.Units {
		return hostconf.DirUnits{Dir: h.unitDir, ReloadWith: func(context.Context) error {
			h.reloads++
			return nil
		}}
	}
	t.Cleanup(func() {
		moveGrantDir = oldGrantDir
		moveOwnerOldValues = oldOwnerOld
		moveUnits = oldUnits
		moveSeedbox = seedbox.Move
		moveSeedboxBack = seedbox.MoveBack
	})
	return h
}

func (h *moveHarness) writeValues(path, body string) {
	h.t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *moveHarness) writeUnit(grant, values string) {
	h.t.Helper()
	service, timer := hostconf.UnitFiles("/usr/local/bin/box", "/etc/s5n/cluster.yaml", grant, values)
	if _, err := (hostconf.DirUnits{Dir: h.unitDir}).Install(service, timer); err != nil {
		h.t.Fatal(err)
	}
}

func (h *moveHarness) unitPaths() (string, string) {
	h.t.Helper()
	g, v, ok, err := hostconf.ReadUpdateUnit(h.unitDir)
	if err != nil || !ok {
		h.t.Fatalf("ReadUpdateUnit = %q, %q, %v, %v", g, v, ok, err)
	}
	return g, v
}

func updateFlagsParsed(t *testing.T, args ...string) *updateFlags {
	t.Helper()
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	o := addUpdateFlags(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestUpdateMovesOldLayoutAndChartsReadNewPaths(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	h.writeValues(h.oldVals, "global:\n  tz: UTC\n")
	h.writeUnit(h.oldGrant, h.oldVals)
	var out strings.Builder
	rep := &say.Plain{W: &out}
	o := updateFlagsParsed(t, "--values", h.oldVals, "--grant", h.oldGrant)
	moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
		if err := opts.Unit(h.newGrant, h.newVals); err != nil {
			return seedbox.MoveResult{}, err
		}
		if _, err := os.Stat(h.oldGrant); err == nil {
			if err := os.Rename(h.oldGrant, h.newGrant); err != nil {
				return seedbox.MoveResult{}, err
			}
			if err := os.Rename(h.oldVals, h.newVals); err != nil {
				return seedbox.MoveResult{}, err
			}
		}
		return seedbox.MoveResult{Moved: true, Files: seedbox.Files{Grant: h.newGrant, Values: h.newVals}}, nil
	}
	t.Setenv(selfupdate.ReexecEnv, "0.11.0")
	run := func(charts *[]string) error {
		b := &boxUpdate{Options: selfupdate.Options{Version: "0.11.0"}, Out: rep, Update: noUpdate(t), Check: noCheck(t)}
		return updateRun{Box: b, Move: updateMove(o, rep), Charts: func(context.Context) error {
			*charts = []string{*o.grantPath, *o.valuesPath}
			return nil
		}}.run(context.Background())
	}
	var charts []string
	if err := run(&charts); err != nil {
		t.Fatal(err)
	}
	if charts[0] != h.newGrant || charts[1] != h.newVals {
		t.Fatalf("chart half read %v, want new paths %s, %s", charts, h.newGrant, h.newVals)
	}
	if !strings.Contains(out.String(), "moved to "+h.newVals) || !strings.Contains(out.String(), "settings") {
		t.Fatalf("transcript lacks moved row:\n%s", out.String())
	}
	if g, v := h.unitPaths(); g != h.newGrant || v != h.newVals {
		t.Fatalf("unit paths = %q, %q, want new paths", g, v)
	}
	info1, err := os.Stat(filepath.Join(h.unitDir, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	reloads1 := h.reloads
	out.Reset()
	charts = nil
	if err := run(&charts); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "moved to") {
		t.Fatalf("second run printed a moved row:\n%s", out.String())
	}
	if h.reloads != reloads1 {
		t.Fatalf("second run reloaded systemd")
	}
	info2, err := os.Stat(filepath.Join(h.unitDir, hostconf.ServiceFile))
	if err != nil {
		t.Fatal(err)
	}
	if !info1.ModTime().Equal(info2.ModTime()) {
		t.Fatalf("second run rewrote the unit")
	}
}

func TestUpdateMoveSkipsCheckNonRootAndCustomGrant(t *testing.T) {
	t.Run("check", func(t *testing.T) {
		setEuid(t, 0)
		h := newMoveHarness(t)
		o := updateFlagsParsed(t, "--values", h.oldVals, "--grant", h.oldGrant, "--check")
		moveSeedbox = func(seedbox.MoveOptions) (seedbox.MoveResult, error) {
			t.Fatal("--check ran Move")
			return seedbox.MoveResult{}, nil
		}
		var buf strings.Builder
		if err := updateMove(o, &say.Plain{W: &buf})(context.Background()); err != nil {
			t.Fatal(err)
		}
		if buf.Len() != 0 {
			t.Fatalf("--check printed %q", buf.String())
		}
	})
	t.Run("non-root", func(t *testing.T) {
		setEuid(t, 1000)
		h := newMoveHarness(t)
		o := updateFlagsParsed(t, "--values", h.oldVals, "--grant", h.oldGrant)
		moveSeedbox = func(seedbox.MoveOptions) (seedbox.MoveResult, error) {
			t.Fatal("non-root ran Move")
			return seedbox.MoveResult{}, nil
		}
		var buf strings.Builder
		if err := updateMove(o, &say.Plain{W: &buf})(context.Background()); err != nil {
			t.Fatal(err)
		}
		if *o.grantPath != h.oldGrant || *o.valuesPath != h.oldVals {
			t.Fatalf("non-root changed paths to %s, %s", *o.grantPath, *o.valuesPath)
		}
	})
	t.Run("custom grant", func(t *testing.T) {
		setEuid(t, 0)
		h := newMoveHarness(t)
		o := updateFlagsParsed(t, "--values", h.oldVals, "--grant", h.oldGrant)
		moveSeedbox = func(seedbox.MoveOptions) (seedbox.MoveResult, error) {
			return seedbox.MoveResult{Reason: seedbox.ReasonGrantNotRoot}, nil
		}
		var buf strings.Builder
		if err := updateMove(o, &say.Plain{W: &buf})(context.Background()); err != nil {
			t.Fatal(err)
		}
		if buf.Len() != 0 {
			t.Fatalf("custom grant printed %q", buf.String())
		}
	})
}

//nolint:gocognit // one test walks the table of cases
func TestUpdateMoveSettingsFileCandidates(t *testing.T) {
	setEuid(t, 0)
	type tc struct {
		name       string
		files      []string
		typed      bool
		timer      bool
		wantChosen string
		wantOthers []string
		wantErr    string
		noMove     bool
	}
	for _, c := range []tc{
		{name: "none exists", wantChosen: "run"},
		{name: "one exists", files: []string{"unit"}, wantChosen: "unit", wantOthers: []string{"run", "owner"}},
		{name: "two hand typed", files: []string{"run", "owner"}, typed: true, wantChosen: "run", wantOthers: []string{"unit", "owner"}},
		{name: "two hand untyped", files: []string{"owner", "unit"}, wantErr: "two settings files found"},
		{name: "two timer", files: []string{"owner", "unit"}, timer: true, noMove: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newMoveHarness(t)
			unitVals := filepath.Join(h.dir, "unit-values.yaml")
			runVals := filepath.Join(h.dir, "run-values.yaml")
			ownerVals := filepath.Join(h.home, ".config", "box", "values.yaml")
			paths := map[string]string{"run": runVals, "unit": unitVals, "owner": ownerVals}
			for _, which := range c.files {
				h.writeValues(paths[which], "global: {}\n")
			}
			h.writeUnit(h.oldGrant, unitVals)
			var called bool
			var got seedbox.MoveOptions
			moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
				called = true
				got = opts
				return seedbox.MoveResult{Reason: seedbox.ReasonGrantNotRoot}, nil
			}
			var buf strings.Builder
			_, err := moveCall{grantPath: h.oldGrant, valuesPath: runVals, typed: c.typed, timer: c.timer, out: &say.Plain{W: &buf}}.run(context.Background())
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				if called {
					t.Fatal("Move ran with two files and no answer")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.noMove {
				if called {
					t.Fatal("timer ran Move with two files")
				}
				return
			}
			if !called {
				t.Fatal("Move did not run")
			}
			if want := paths[c.wantChosen]; got.ValuesPath != want {
				t.Fatalf("chosen values = %q, want %q", got.ValuesPath, want)
			}
			for _, other := range c.wantOthers {
				found := false
				for _, v := range got.OtherValues {
					if v == paths[other] {
						found = true
					}
				}
				if !found {
					t.Errorf("OtherValues = %v, want %q", got.OtherValues, paths[other])
				}
			}
		})
	}
}

func TestUpdateMoveReasonRows(t *testing.T) {
	h := newMoveHarness(t)
	cases := []struct {
		res  seedbox.MoveResult
		want []string
		none bool
	}{
		{seedbox.MoveResult{Reason: seedbox.ReasonHomeUnwritable, UID: 1000, Folder: filepath.Join(h.home, ".config", "s5n")}, []string{"not moved", "uid 1000 can't write to " + filepath.Join(h.home, ".config", "s5n")}, false},
		{seedbox.MoveResult{Reason: seedbox.ReasonSettingsUnreadable, UID: 1000, Folder: filepath.Dir(h.oldVals)}, []string{"not moved", "uid 1000 can't change " + filepath.Dir(h.oldVals)}, false},
		{seedbox.MoveResult{Reason: seedbox.ReasonNoLogin}, []string{"not moved", "the grant has no login"}, false},
		{seedbox.MoveResult{Reason: seedbox.ReasonNoLogin, LoginRoot: true}, []string{"not moved", "the login is root"}, false},
		{seedbox.MoveResult{Reason: seedbox.ReasonNoPUID}, []string{"not moved", "the grant has no puid"}, false},
		{seedbox.MoveResult{Reason: seedbox.ReasonNewPathTaken, Path: h.newVals}, []string{"not moved", h.newVals + " already exists"}, false},
		{seedbox.MoveResult{Reason: seedbox.ReasonFolderShared, Folder: "/srv/s5n"}, []string{"not moved", "others can write to /srv/s5n"}, false},
		{seedbox.MoveResult{Reason: seedbox.ReasonGrantNotRoot}, nil, true},
	}
	for _, c := range cases {
		row, ok := reasonRow(c.res)
		if c.none {
			if ok {
				t.Errorf("reason %s printed a row", c.res.Reason)
			}
			continue
		}
		if !ok {
			t.Errorf("reason %s printed no row", c.res.Reason)
			continue
		}
		text := say.PlainRow(row)
		for _, want := range c.want {
			if !strings.Contains(text, want) {
				t.Errorf("reason %s row %q lacks %q", c.res.Reason, text, want)
			}
		}
	}
}

func TestUpdateMoveErrorTimerWarnsWhenRootIsOnlyGrant(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	moveSeedbox = func(seedbox.MoveOptions) (seedbox.MoveResult, error) {
		return seedbox.MoveResult{}, errors.New("boom")
	}
	var buf strings.Builder
	_, err := moveCall{grantPath: h.oldGrant, valuesPath: h.oldVals, timer: true, out: &say.Plain{W: &buf}}.run(context.Background())
	if err != nil {
		t.Fatalf("timer stopped with only root.yaml: %v", err)
	}
	if !strings.Contains(buf.String(), "boom") {
		t.Fatalf("timer did not warn: %q", buf.String())
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(h.oldGrant), "bob.yaml"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (moveCall{grantPath: h.oldGrant, valuesPath: h.oldVals, timer: true, out: &say.Plain{W: &buf}}).run(context.Background()); err == nil {
		t.Fatal("timer went on with another grant present")
	}
	if _, err := (moveCall{grantPath: h.oldGrant, valuesPath: h.oldVals, out: &say.Plain{W: &buf}}).run(context.Background()); err == nil {
		t.Fatal("hand update went on after Move's error")
	}
}

func TestCustomGrantReturnsBeforeComparingOtherSettings(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	customGrant := filepath.Join(filepath.Dir(h.oldGrant), "bob.yaml")
	grant, err := os.ReadFile(h.oldGrant)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customGrant, grant, 0o600); err != nil {
		t.Fatal(err)
	}
	unitVals := filepath.Join(h.dir, "unit-values.yaml")
	h.writeValues(h.oldVals, "global: {}\n")
	h.writeValues(unitVals, "global: {}\n")
	h.writeUnit(h.oldGrant, unitVals)
	moveSeedbox = func(seedbox.MoveOptions) (seedbox.MoveResult, error) {
		t.Fatal("Move ran for a custom grant")
		return seedbox.MoveResult{}, nil
	}
	var buf strings.Builder
	files, err := (moveCall{grantPath: customGrant, valuesPath: h.oldVals, out: &say.Plain{W: &buf}}).run(context.Background())
	if err != nil {
		t.Fatalf("custom grant ran the settings search: %v", err)
	}
	if files.Grant != customGrant || files.Values != h.oldVals {
		t.Fatalf("files = %+v, want the custom grant and values unchanged", files)
	}
	if buf.Len() != 0 {
		t.Fatalf("custom grant printed %q", buf.String())
	}
}

func TestUpdateAfterMoveIgnoresOwnerOldSettingsFile(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	grant, err := os.ReadFile(h.oldGrant)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.oldGrant); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.newGrant, grant, 0o600); err != nil {
		t.Fatal(err)
	}
	h.writeValues(h.newVals, "global: {}\n")
	h.writeValues(h.oldVals, "owner: wrote this\n")
	h.writeUnit(h.newGrant, h.newVals)
	called := false
	moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
		called = true
		return seedbox.MoveResult{Moved: true, Files: seedbox.Files{Grant: h.newGrant, Values: h.newVals}}, nil
	}
	var buf strings.Builder
	files, err := (moveCall{grantPath: h.newGrant, valuesPath: h.newVals, out: &say.Plain{W: &buf}}).run(context.Background())
	if err != nil {
		t.Fatalf("update stopped after the move: %v\n%s", err, buf.String())
	}
	if !called {
		t.Fatal("Move did not run")
	}
	if files.Grant != h.newGrant || files.Values != h.newVals {
		t.Fatalf("files = %+v, want new paths", files)
	}
	out := buf.String()
	if !strings.Contains(out, h.oldVals+" is ignored") || !strings.Contains(out, "box reads "+h.newVals) {
		t.Fatalf("transcript lacks ignored row:\n%s", out)
	}
}

func TestUpdateWithHandWrittenUnitWithoutFlagsGoesOn(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	h.writeValues(h.oldVals, "global: {}\n")
	unitPath := filepath.Join(h.unitDir, hostconf.ServiceFile)
	original := "[Service]\nExecStart=/usr/local/bin/box update --timer\n"
	if err := os.WriteFile(unitPath, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
		if opts.ValuesPath != h.oldVals {
			t.Fatalf("Move values = %q, want %q", opts.ValuesPath, h.oldVals)
		}
		if err := opts.Unit(h.newGrant, h.newVals); err != nil {
			return seedbox.MoveResult{}, err
		}
		return seedbox.MoveResult{Moved: true, Files: seedbox.Files{Grant: h.newGrant, Values: h.newVals}}, nil
	}
	var buf strings.Builder
	files, err := (moveCall{grantPath: h.oldGrant, valuesPath: h.oldVals, out: &say.Plain{W: &buf}}).run(context.Background())
	if err != nil {
		t.Fatalf("hand-written unit stopped the update: %v", err)
	}
	if files.Grant != h.newGrant || files.Values != h.newVals {
		t.Fatalf("files = %+v, want new paths", files)
	}
	if got, err := os.ReadFile(unitPath); err != nil || string(got) != original {
		t.Fatalf("unit without flags changed: %q, %v", got, err)
	}
}

func TestStoppedBeforeUnitTimerOldArgumentsFindNewFiles(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	h.writeValues(h.oldVals, "global:\n  tz: UTC\n")
	h.writeUnit(h.oldGrant, h.oldVals)
	if err := os.Rename(h.oldGrant, h.newGrant); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(h.oldVals, h.newVals); err != nil {
		t.Fatal(err)
	}
	moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
		if err := opts.Unit(h.newGrant, h.newVals); err != nil {
			return seedbox.MoveResult{}, err
		}
		return seedbox.MoveResult{Moved: true, Files: seedbox.Files{Grant: h.newGrant, Values: h.newVals}}, nil
	}
	var buf strings.Builder
	files, err := (moveCall{grantPath: h.newGrant, valuesPath: h.newVals, timer: true, out: &say.Plain{W: &buf}}).run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if files.Grant != h.newGrant || files.Values != h.newVals {
		t.Fatalf("files = %+v, want new paths", files)
	}
	if g, v := h.unitPaths(); g != h.newGrant || v != h.newVals {
		t.Fatalf("unit paths = %q, %q, want new paths", g, v)
	}
}

func TestNoSettingsPrintsGrantRow(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	_ = os.Remove(h.oldVals)
	h.writeUnit(h.oldGrant, h.oldVals)
	moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
		if err := opts.Unit(h.newGrant, h.newVals); err != nil {
			return seedbox.MoveResult{}, err
		}
		return seedbox.MoveResult{Moved: true, Files: seedbox.Files{Grant: h.newGrant, Values: h.newVals}}, nil
	}
	var buf strings.Builder
	if _, err := (moveCall{grantPath: h.oldGrant, valuesPath: h.oldVals, out: &say.Plain{W: &buf}}).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "grant") || !strings.Contains(buf.String(), "moved to "+h.newGrant) {
		t.Fatalf("transcript = %q, want grant moved row", buf.String())
	}
	if !strings.Contains(buf.String(), "moved to") {
		t.Fatal("no moved row")
	}
}

func TestNewInstallMovesBeforeTheUnitIsWritten(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	h.writeValues(h.oldVals, "global: {}\n")
	var buf strings.Builder
	moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
		if err := opts.Unit(h.newGrant, h.newVals); err != nil {
			return seedbox.MoveResult{}, err
		}
		return seedbox.MoveResult{Moved: true, Files: seedbox.Files{Grant: h.newGrant, Values: h.newVals}}, nil
	}
	o := &initFlags{fs: flag.NewFlagSet("configure", flag.ContinueOnError), grantPath: &h.oldGrant, valuesPath: &h.oldVals}
	if err := moveNewInstall(context.Background(), o, &say.Plain{W: &buf}); err != nil {
		t.Fatal(err)
	}
	if *o.grantPath != h.newGrant || *o.valuesPath != h.newVals {
		t.Fatalf("flags = %s, %s, want new paths", *o.grantPath, *o.valuesPath)
	}
}
