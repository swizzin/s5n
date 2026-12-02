package setup

// A host path backs a static volume from the first apply on, so configure never moves
// one: a re-run shows the two paths as they are, and a flag naming another is refused
// before anything is written. Moving one is the manual recipe in docs/box.md.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/seedbox"
)

// installedOn answers "this box's volumes or release are already in the cluster" and
// records what it was asked.
func (h *harness) installedOn(answer bool) *askedVolumes {
	asked := &askedVolumes{answer: answer}
	h.decision.Installed = asked.fn
	return asked
}

// askedVolumes is the Installed seam: a fixed answer and the call it saw.
type askedVolumes struct {
	answer bool
	err    error
	seen   bool
	ns     string
	vols   []seedbox.Volume
}

func (a *askedVolumes) fn(_ context.Context, ns string, vols []seedbox.Volume) (bool, error) {
	a.seen, a.ns, a.vols = true, ns, vols
	return a.answer, a.err
}

// A guided re-run on an installed box does not ask for the paths: a path that answers
// is one apply refuses to change, so the question could only produce the state where
// the files and the cluster disagree.
func TestAnInstalledBoxIsNotAskedForItsPaths(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, reRunGrant)
	write(t, h.valuesPath, reRunValues)
	asked := h.installedOn(true)
	h.prompt.inputs = []string{"old.example.com"}

	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("a re-run on an installed box was refused: %v\n%s", err, h.out)
	}
	if !asked.seen {
		t.Fatal("configure never asked the cluster whether this box is installed")
	}
	if asked.ns != "seedbox" {
		t.Errorf("the cluster was asked about namespace %q, want the grant's seedbox", asked.ns)
	}
	if len(asked.vols) != 2 || asked.vols[0].Claim != "seedbox-s5n-data" {
		t.Errorf("the cluster was asked about volumes %+v, want this box's two claims", asked.vols)
	}
	for _, event := range h.prompt.events {
		if strings.HasPrefix(event, "input:storage.") {
			t.Fatalf("the re-run asked %s, and an installed box's paths do not move", event)
		}
	}
	// Shown as they are, with the one thing a person can do about it.
	out := h.out.String()
	for _, want := range []string{"/srv/s5n/data", "/srv/s5n/config", "moving it is manual"} {
		if !strings.Contains(out, want) {
			t.Errorf("the run does not say %q:\n%s", want, out)
		}
	}
	if len(res.GrantChanged) != 0 {
		t.Errorf("the re-run spliced %v into the grant, want nothing", res.GrantChanged)
	}
}

// `--data-path` naming another root on an installed box is refused before the first
// write, naming the path the box has and the recipe. Nothing in either file changes,
// and no directory is made.
func TestAnInstalledBoxRefusesANewDataPath(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flag  func(*Options)
		want  string
		value string
	}{
		{"--data-path", func(o *Options) { o.DataPath = "/srv/s5n/library" }, "--data-path", "/srv/s5n/library"},
		{"--config-path", func(o *Options) { o.ConfigPath = "/srv/s5n/settings" }, "--config-path", "/srv/s5n/settings"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			write(t, h.grantPath, reRunGrant)
			write(t, h.valuesPath, reRunValues)
			h.installedOn(true)
			grantBefore := h.read(h.grantPath)
			opts := h.unattended()
			opts.Domain = "old.example.com"
			opts.Apps = []string{"alpha"}
			tc.flag(&opts)

			_, err := h.run(opts)
			if err == nil {
				t.Fatalf("%s was accepted on an installed box:\n%s", tc.name, h.out)
			}
			for _, want := range []string{tc.want, tc.value, "moving it is manual", "Storage"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %q: %v", want, err)
				}
			}
			if got := h.read(h.grantPath); got != grantBefore {
				t.Errorf("a refused path rewrote the grant:\n%s", got)
			}
			if got := h.read(h.valuesPath); got != reRunValues {
				t.Errorf("a refused path rewrote the values file:\n%s", got)
			}
			if len(h.host.mkdirs) > 0 {
				t.Errorf("a refused path made directories: %v", h.host.mkdirs)
			}
			if len(h.applied) > 0 {
				t.Error("a refused path handed over to apply")
			}
		})
	}
}

// The same path is not a move: an unattended re-run answers with what the box has and
// the run splices nothing.
func TestAnInstalledBoxKeepsThePathItHas(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, reRunGrant)
	write(t, h.valuesPath, reRunValues)
	h.installedOn(true)
	opts := h.unattended()
	opts.Domain = "old.example.com"
	opts.Apps = []string{"alpha"}

	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("a re-run with the same paths was refused: %v\n%s", err, h.out)
	}
	if len(res.GrantChanged) != 0 {
		t.Errorf("the re-run spliced %v into the grant, want nothing", res.GrantChanged)
	}
	if len(h.applied) != 1 {
		t.Errorf("the re-run did not hand over to apply")
	}
}

// A box with a grant but no volume or release yet is a fresh install: the paths are
// still questions, because nothing backs them.
func TestABoxWithNoVolumeIsStillAskedForItsPaths(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, reRunGrant)
	write(t, h.valuesPath, reRunValues)
	h.installedOn(false)
	h.prompt.inputs = []string{"old.example.com", "/srv/s5n/library", "/srv/s5n/settings"}

	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("a re-run was refused: %v\n%s", err, h.out)
	}
	want := []string{"input:storage.data.path", "input:storage.config.path"}
	got := strings.Join(h.prompt.events, ",")
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("an unbacked path was not asked: %s", got)
		}
	}
	if !strings.Contains(strings.Join(res.GrantChanged, ","), "storage.data.path") {
		t.Errorf("the new path did not reach the grant: %v", res.GrantChanged)
	}
}

// A cluster box cannot read is not a refusal: configure cannot tell, so it asks the
// way it always has and says once what it could not read.
func TestAnUnreadableClusterStillAsks(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, reRunGrant)
	write(t, h.valuesPath, reRunValues)
	asked := h.installedOn(false)
	asked.err = errors.New("no kubeconfig")
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok-unattended"}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("an unreadable cluster refused the run: %v\n%s", err, h.out)
	}
	if !asked.seen {
		t.Fatal("configure never asked the cluster")
	}
	if out := h.out.String(); !strings.Contains(out, "no kubeconfig") {
		t.Errorf("the run does not say what it could not read:\n%s", out)
	}
}
