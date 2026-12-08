package setup

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// ---- configure refuses a data path the apps cannot write --------------------

// A root-owned data path with nobody's files in it leaves the ids to the flags, and
// an unattended run refuses before a file or a release exists.
func TestUnattendedRefusesADataPathTheAppsCannotWrite(t *testing.T) {
	h := newHarness(t)
	h.host.owners["/srv/s5n/data"] = owner{0, 0}
	opts := h.unattended()
	opts.Apps = []string{"alpha"}

	_, err := h.run(opts)
	if err == nil {
		t.Fatalf("a data path the box's user cannot write was accepted:\n%s", h.out)
	}
	subject, ok := say.SubjectOf(err)
	if !ok {
		t.Fatalf("refusal is not a subject row: %v", err)
	}
	fact := "the box's user (1000:1000) cannot write /srv/s5n/data"
	if got := strings.Join(subject.Facts, " "); !strings.Contains(got, fact) {
		t.Fatalf("refusal says %q, want %q", got, fact)
	}
	if subject.Command != "sudo chown 1000:1000 /srv/s5n/data" {
		t.Fatalf("command = %q, want the chown that fixes it", subject.Command)
	}
	if h.exists(h.grantPath) || h.exists(h.valuesPath) {
		t.Fatal("a refused run wrote a file")
	}
	if len(h.applied) != 0 {
		t.Fatal("a refused run reached apply")
	}
}

// An ACL can let the box's user write a directory owned by someone else: the check
// is the answer, not the owner, and no note claims otherwise.
func TestAWritePathWithAnotherOwnerIsAcceptedWhenItIsWritable(t *testing.T) {
	h := newHarness(t)
	h.host.owners["/srv/s5n/data"] = owner{0, 0}
	h.host.access["/srv/s5n/data"] = AccessWritable
	opts := h.unattended()
	opts.Apps = []string{"alpha"}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("a writable data path with another owner was refused: %v\n%s", err, h.out)
	}
	if strings.Contains(strings.Join(h.prompt.notes, "\n"), "cannot write") {
		t.Fatalf("the report claims the apps cannot write a writable path:\n%s", h.out)
	}
}

// The owner matching is not enough: a 0500 directory is the same owner and still
// cannot be written.
func TestTheOwnerMatchingDoesNotMakeADirectoryWritable(t *testing.T) {
	h := newHarness(t)
	h.host.access["/srv/s5n/data"] = AccessDenied
	opts := h.unattended()
	opts.Apps = []string{"alpha"}

	_, err := h.run(opts)
	if err == nil || !strings.Contains(err.Error(), "the box's user (1000:1000) cannot write /srv/s5n/data") {
		t.Fatalf("error = %v, want the same-owner refusal", err)
	}
	if note := strings.Join(h.prompt.notes, "\n"); !strings.Contains(note, "the apps cannot write there as it is") {
		t.Fatalf("the report does not note a same-owner 0500 directory:\n%s", note)
	}
}

// A mount root owned by root with the two trees in the box's name is what a single
// disk mounted at the data path looks like, and it must keep working.
func TestWritableTreesUnderAnUnwritableRootAreAccepted(t *testing.T) {
	h := newHarness(t)
	h.host.owners["/srv/s5n/data"] = owner{0, 0}
	for _, name := range []string{"downloads", "media"} {
		p := "/srv/s5n/data/" + name
		h.host.dirs[p] = true
		h.host.owners[p] = owner{1000, 1000}
	}
	opts := h.unattended()
	opts.Apps = []string{"alpha"}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("a writable downloads/ and media/ under a root-owned mount was refused: %v\n%s", err, h.out)
	}
	if strings.Contains(strings.Join(h.prompt.notes, "\n"), "cannot write") {
		t.Fatalf("the report claims the apps cannot write their own trees:\n%s", h.out)
	}
}

// An installed box keeps its paths: the note is the truth, and a change of owner is
// the manual recipe, not a refusal that would hide the release.
func TestAnInstalledBoxKeepsTheNoteOnly(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, reRunGrant)
	write(t, h.valuesPath, reRunValues)
	h.decision.Installed = func(context.Context, string, []seedbox.Volume) (bool, error) {
		return true, nil
	}
	h.host.owners["/srv/s5n/data"] = owner{0, 0}
	h.host.access["/srv/s5n/data"] = AccessDenied
	opts := h.unattended()
	opts.Domain, opts.DataPath, opts.ConfigPath = "", "", ""
	opts.Apps = []string{"alpha"}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("an installed box was refused: %v\n%s", err, h.out)
	}
	if !strings.Contains(strings.Join(h.prompt.notes, "\n"), "cannot write") {
		t.Fatalf("the report no longer tells the truth about the owner:\n%s", h.out)
	}
}

// A migration renames the source's directories as root afterwards, so it keeps the
// note and does not refuse before its own step.
func TestAdoptingKeepsTheNoteOnly(t *testing.T) {
	h := newHarness(t)
	h.host.owners["/srv/s5n/data"] = owner{0, 0}
	h.host.access["/srv/s5n/data"] = AccessDenied
	opts := h.unattended()
	opts.Adopting = true
	opts.Apps = []string{"alpha"}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("an adopting run was refused before it could rename: %v\n%s", err, h.out)
	}
	if !strings.Contains(strings.Join(h.prompt.notes, "\n"), "cannot write") {
		t.Fatalf("the report no longer tells the truth about the owner:\n%s", h.out)
	}
}

// A read-only filesystem is not a chown: the message says so and offers no command
// that cannot work.
func TestAReadOnlyDataPathSaysSoWithoutAChown(t *testing.T) {
	h := newHarness(t)
	h.host.owners["/srv/s5n/data"] = owner{0, 0}
	h.host.access["/srv/s5n/data"] = AccessReadOnly
	opts := h.unattended()
	opts.Apps = []string{"alpha"}

	_, err := h.run(opts)
	if err == nil {
		t.Fatal("a read-only data path was accepted")
	}
	if !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("refusal does not say read-only: %v", err)
	}
	if strings.Contains(err.Error(), "chown") {
		t.Fatalf("refusal offers a chown on a read-only filesystem: %v", err)
	}
	if subject, ok := say.SubjectOf(err); ok && subject.Command != "" {
		t.Fatalf("command = %q, want none on a read-only filesystem", subject.Command)
	}
}

// A guided run stops with the same chown: going on ends in a failed wiring Job. The report
// is shown first, and no file or directory is made.
func TestGuidedStopsOnADataPathTheAppsCannotWrite(t *testing.T) {
	h := newHarness(t)
	h.host.owners["/srv/s5n/data"] = owner{0, 0}
	delete(h.host.dirs, "/srv/s5n/config")
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha"}}

	_, err := h.run(h.options())
	subject, ok := say.SubjectOf(err)
	if !ok {
		t.Fatalf("error = %v, want the data path's refusal\n%s", err, h.out)
	}
	if subject.Command != "sudo chown 1000:1000 /srv/s5n/data" {
		t.Fatalf("command = %q, want the chown that fixes it", subject.Command)
	}
	if !strings.Contains(strings.Join(h.prompt.notes, "\n"), "cannot write") {
		t.Fatalf("the report was not shown before the stop:\n%s", h.out)
	}
	if h.exists(h.grantPath) || h.exists(h.valuesPath) || len(h.host.mkdirs) != 0 || len(h.applied) != 0 {
		t.Fatal("a stopped run wrote something")
	}
}

// A guided run on an installed box keeps the note and goes on.
func TestGuidedOnAnInstalledBoxKeepsTheNote(t *testing.T) {
	h := newHarness(t)
	write(t, h.grantPath, reRunGrant)
	write(t, h.valuesPath, reRunValues)
	h.decision.Installed = func(context.Context, string, []seedbox.Volume) (bool, error) {
		return true, nil
	}
	h.host.access["/srv/s5n/data"] = AccessDenied
	h.prompt.inputs = []string{"box.example.com"}
	h.prompt.multis = [][]string{{"alpha"}}

	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("an installed box was refused: %v\n%s", err, h.out)
	}
	if !strings.Contains(strings.Join(h.prompt.notes, "\n"), "cannot write") {
		t.Fatalf("the report dropped the note:\n%s", h.out)
	}
}

// ---- the check before a cluster exists --------------------------------------

// A missing data path is the same refusal configure makes, before anything is
// installed.
func TestPreflightRefusesAMissingDataPath(t *testing.T) {
	h := newFakeHost()
	err := Preflight(h, Options{DataPath: "/srv/data", GrantPath: "/etc/s5n/grant.yaml", PUID: 1000, PGID: 1000}, nil)
	want := "--data-path /srv/data does not exist: create it (or mount its disk), then run box bootstrap again"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

// The ids are owners' own answer: an empty path takes the flags, so the check is
// against the account the apps will run as.
func TestPreflightRefusesADataPathTheAppsCannotWrite(t *testing.T) {
	h := newFakeHost()
	h.dirs["/srv/data"] = true
	h.owners["/srv/data"] = owner{0, 0}
	err := Preflight(h, Options{DataPath: "/srv/data", GrantPath: "/etc/s5n/grant.yaml", PUID: 1000, PGID: 1000}, nil)
	if err == nil {
		t.Fatal("a data path the box's user cannot write was accepted")
	}
	if !strings.Contains(err.Error(), "the box's user (1000:1000) cannot write /srv/data") {
		t.Fatalf("error = %v, want the chown refusal", err)
	}
}

// owners also reads the ids from files already on the data path, so the check asks
// about the account that owns them, not the flags.
func TestPreflightUsesTheDataPathsOwner(t *testing.T) {
	h := newFakeHost()
	h.dirs["/srv/data"] = true
	h.owners["/srv/data"] = owner{1500, 1600}
	h.listing["/srv/data"] = []DirEntry{{Name: "downloads", IsDir: true}}
	opts := Options{DataPath: "/srv/data", GrantPath: "/etc/s5n/grant.yaml", PUID: 1000, PGID: 1000}
	if err := Preflight(h, opts, nil); err != nil {
		t.Fatalf("the data path's own owner was refused: %v", err)
	}
}

// A root id comes through owners, with the message that names where the 0 was.
func TestPreflightRefusesARootID(t *testing.T) {
	h := newFakeHost()
	h.dirs["/srv/data"] = true
	err := Preflight(h, Options{
		DataPath: "/srv/data", GrantPath: "/etc/s5n/grant.yaml",
		PUID: 0, PGID: 0, PUIDSet: true, PGIDSet: true,
	}, nil)
	if err == nil {
		t.Fatal("puid and pgid 0 were accepted")
	}
	want := "--puid 0 and --pgid 0: the apps do not run as root"
	if err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

// The two trees in the box's name are enough, as they are for configure.
func TestPreflightAcceptsWritableTreesUnderARootOwnedMount(t *testing.T) {
	h := newFakeHost()
	h.dirs["/srv/data"] = true
	h.owners["/srv/data"] = owner{0, 0}
	for _, name := range []string{"downloads", "media"} {
		p := "/srv/data/" + name
		h.dirs[p] = true
		h.owners[p] = owner{1000, 1000}
	}
	opts := Options{DataPath: "/srv/data", GrantPath: "/etc/s5n/grant.yaml", PUID: 1000, PGID: 1000}
	if err := Preflight(h, opts, nil); err != nil {
		t.Fatalf("writable trees under a root-owned mount were refused: %v", err)
	}
}

// stepRecorder keeps every step a run starts: a live-only line writes nothing to
// the transcript, so this is the seam that sees it.
type stepRecorder struct {
	say.Reporter
	started []string
}

func (r *stepRecorder) Start(op say.Op) say.Handle {
	r.started = append(r.started, op.StartLine())
	return r.Reporter.Start(op)
}

// bootstrap's host check reads the filesystem and walks the data path's owners
// before its first section prints: the screen says so while it runs, and the
// transcript keeps the section as docs/output.md draws it.
func TestBootstrapSaysWhatItsHostCheckIsReading(t *testing.T) {
	h := newFakeHost()
	h.dirs["/srv/data"] = true
	h.owners["/srv/data"] = owner{1000, 1000}
	var out bytes.Buffer
	rec := &stepRecorder{Reporter: &say.Plain{W: &out}}
	if err := Preflight(h, Options{DataPath: "/srv/data", GrantPath: "/etc/s5n/grant.yaml", PUID: 1000, PGID: 1000}, rec); err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if len(rec.started) == 0 {
		t.Fatal("the check started no step")
	}
	if got := rec.started[0]; !strings.Contains(got, "checking the data path") {
		t.Fatalf("the step is %q, want the host read", got)
	}
	if got := strings.TrimSpace(out.String()); got != "" {
		t.Fatalf("the read wrote a transcript line: %q", got)
	}
}
