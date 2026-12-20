package setup

import (
	"strings"
	"testing"
)

// A settings directory an older install left owned by another user is given to the
// box's ids, in the row apply prints for it, and is not counted as one this run made.
func TestConfigureGivesASettingsDirectoryWithTheWrongOwner(t *testing.T) {
	h := newHarness(t)
	h.host.dirs["/srv/s5n/config/alpha"] = true
	h.host.owners["/srv/s5n/config/alpha"] = owner{0, 0}
	h.host.dirs["/srv/s5n/config/beta"] = true
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha", "beta"}}

	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if contains(res.Created, "/srv/s5n/config/alpha") {
		t.Fatalf("created = %v, want the directory that was already there left out", res.Created)
	}
	if len(res.Given) != 1 || res.Given[0] != "/srv/s5n/config/alpha" {
		t.Fatalf("given = %v, want only the directory with another owner", res.Given)
	}
	if len(h.host.owns) != 1 {
		t.Fatalf("the host's own step ran %d times, want once", len(h.host.owns))
	}
	own := h.host.owns[0]
	if own.root != "/srv/s5n/config" || own.uid != 1000 || own.gid != 1000 {
		t.Fatalf("the plan was given root %q and %d:%d, want /srv/s5n/config and 1000:1000", own.root, own.uid, own.gid)
	}
	if got := strings.Join(own.plan.Wrong, " "); got != "/srv/s5n/config/alpha" {
		t.Fatalf("the plan's wrong-owned directories = %q, want alpha", got)
	}
	if len(own.plan.Missing) != 0 {
		t.Fatalf("the plan's missing directories = %v, want none", own.plan.Missing)
	}
	out := h.out.String()
	if !strings.Contains(out, "✓ ownership") || !strings.Contains(out, "1 given to 1000:1000") {
		t.Fatalf("the receipt does not say the directory was given to the box's owner:\n%s", out)
	}
	if strings.Contains(out, "✓ directories") {
		t.Fatalf("the receipt says a directory was made that was not:\n%s", out)
	}
	if got := h.host.owners["/srv/s5n/config/alpha"]; got != (owner{1000, 1000}) {
		t.Fatalf("alpha is owned by %+v, want 1000:1000", got)
	}
	for _, p := range h.host.chowns {
		if p == "/srv/s5n/config/beta" {
			t.Fatalf("beta was already the box's and was chowned again")
		}
	}
}

// configure hands the settings directories to the same step apply uses, anchored on
// the config root: it does not make them itself.
func TestConfigureDoesNotMakeSettingsDirectoriesItself(t *testing.T) {
	h := newHarness(t)
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	for _, made := range h.host.mkdirs {
		if strings.HasPrefix(made, "/srv/s5n/config/") {
			t.Fatalf("%s was made with MkdirAll, want the config root's own step to make it", made)
		}
	}
	if len(h.host.owns) != 1 {
		t.Fatalf("the host's own step ran %d times, want once", len(h.host.owns))
	}
	if got := strings.Join(h.host.owns[0].plan.Missing, " "); got != "/srv/s5n/config/alpha" {
		t.Fatalf("the plan's missing directories = %q, want the one this run makes", got)
	}
}

// A settings directory swapped for a link stops configure while it plans, before the
// host's own step runs, with the sentence settingsdirs gives it.
func TestConfigureRefusesALinkedSettingsDirectory(t *testing.T) {
	h := newHarness(t)
	h.host.links["/srv/s5n/config/alpha"] = "/srv/elsewhere"
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha"}}

	_, err := h.run(h.options())
	if err == nil || !strings.Contains(err.Error(), "/srv/s5n/config/alpha") || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("error = %v, want the link refused by name", err)
	}
	if len(h.host.owns) != 0 {
		t.Fatalf("the host's own step ran over the plan %v, want nothing written", h.host.owns)
	}
}

// Something that is not a directory at a settings path is refused by name too: an app
// keeps its settings in a directory.
func TestConfigureRefusesAFileAtASettingsPath(t *testing.T) {
	h := newHarness(t)
	h.host.files["/srv/s5n/config/alpha"] = 0
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha"}}

	_, err := h.run(h.options())
	if err == nil || !strings.Contains(err.Error(), "/srv/s5n/config/alpha") || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("error = %v, want the file refused by name", err)
	}
	if len(h.host.owns) != 0 {
		t.Fatalf("the host's own step ran over the plan %v, want nothing written", h.host.owns)
	}
}

// A second run over a box configure already made has nothing to plan: every settings
// directory is there with the box's owner, so neither row is printed.
func TestAReRunMakesNoSettingsDirectory(t *testing.T) {
	h := newHarness(t)
	opts := h.unattended()
	opts.Apps = []string{"alpha", "beta"}
	opts.SetTransient = map[string]string{"apps.beta.token": "token"}
	if _, err := h.run(opts); err != nil {
		t.Fatalf("first run: %v\n%s", err, h.out)
	}

	h.out.Reset()
	h.host.owns = nil
	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("re-run: %v\n%s", err, h.out)
	}
	if len(res.Created) != 0 || len(res.Given) != 0 {
		t.Fatalf("the re-run made %v and gave %v, want nothing", res.Created, res.Given)
	}
	if out := h.out.String(); strings.Contains(out, "✓ directories") || strings.Contains(out, "✓ ownership") {
		t.Fatalf("the re-run printed a directory row:\n%s", out)
	}
}
