package release

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/settingsdirs"
)

// fakeDirHost is the settings directories as a test says they are. Anything not
// named is missing, so a test names only what it wants there; allExisting stands
// in for a box configure already prepared. A directory's owner is the grant's
// 1000:1000 unless owners says otherwise.
type fakeDirHost struct {
	allExisting bool
	existing    map[string]bool
	links       map[string]bool
	files       map[string]bool
	owners      map[string]dirOwner
	mkdirErr    error

	mkdirs []string
	chowns []dirChown
	// reads counts every stat, so a test can say the host was never read.
	reads int
}

type dirOwner struct {
	uid int
	gid int
}

type dirChown struct {
	path string
	uid  int
	gid  int
}

func (h *fakeDirHost) Lstat(p string) (settingsdirs.Stat, error) {
	h.reads++
	if h.links[p] {
		return settingsdirs.Stat{Symlink: true}, nil
	}
	if h.files[p] {
		return settingsdirs.Stat{}, nil
	}
	if h.existing[p] || h.allExisting {
		owner := dirOwner{uid: 1000, gid: 1000}
		if o, ok := h.owners[p]; ok {
			owner = o
		}
		return settingsdirs.Stat{IsDir: true, UID: owner.uid, GID: owner.gid}, nil
	}
	return settingsdirs.Stat{}, fs.ErrNotExist
}

// Own is the write step as a test can read it back: what it made and who it gave
// it to.
func (h *fakeDirHost) Own(_ string, plan settingsdirs.Plan, uid, gid int) (created []string, err error) {
	if h.mkdirErr != nil {
		if len(plan.Missing) > 0 {
			return nil, fmt.Errorf("create %s: %w", plan.Missing[0], h.mkdirErr)
		}
	}
	for _, p := range plan.Missing {
		h.mkdirs = append(h.mkdirs, p)
		h.chowns = append(h.chowns, dirChown{path: p, uid: uid, gid: gid})
		created = append(created, p)
	}
	return created, nil
}

// orderConfirm keeps the screen as it stood when the question was asked: the plan
// has to name a write before a person can answer it (invariant 13).
type orderConfirm struct {
	out    *bytes.Buffer
	answer bool
	asked  bool
	before string
}

func (c *orderConfirm) Ask(string, bool) (bool, error) {
	c.asked = true
	c.before = c.out.String()
	return c.answer, nil
}

func (f *fakes) askWith(answer bool) *orderConfirm {
	c := &orderConfirm{out: f.out, answer: answer}
	f.app.Confirm = c
	return c
}

// TestApplyMakesTheSettingsDirectoryAnInstanceNeeds: an enabled app's directory
// missing from the config path is the plan's to say and apply's to make, owned by
// the grant's ids. A kubelet making it would make it root-owned instead.
func TestApplyMakesTheSettingsDirectoryAnInstanceNeeds(t *testing.T) {
	f := newFakes(t)
	f.host = &fakeDirHost{}
	sonarr := filepath.Join(f.configPath, "sonarr")
	qbt := filepath.Join(f.configPath, "qbittorrent")
	confirm := f.askWith(true)

	if _, err := f.apply(t); err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if !strings.Contains(confirm.before, sonarr) {
		t.Fatalf("the plan does not name %s before the question:\n%s", sonarr, confirm.before)
	}
	if got := strings.Join(f.host.mkdirs, " "); got != qbt+" "+sonarr {
		t.Fatalf("made %q, want the two enabled apps' directories", got)
	}
	for _, c := range f.host.chowns {
		if c.uid != 1000 || c.gid != 1000 {
			t.Fatalf("%s was given to %d:%d, want the grant's 1000:1000", c.path, c.uid, c.gid)
		}
	}
	if len(f.host.chowns) != 2 {
		t.Fatalf("chowned %v, want one per directory", f.host.chowns)
	}
	if !strings.Contains(f.out.String(), "directories") {
		t.Fatalf("the run does not say it made them:\n%s", f.out)
	}
}

// TestAnsweredNoMakesNoDirectory: the question comes before the write, always.
func TestAnsweredNoMakesNoDirectory(t *testing.T) {
	f := newFakes(t)
	f.host = &fakeDirHost{}
	f.askWith(false)

	res, err := f.apply(t)
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("apply = %v, want the cancellation", err)
	}
	if res.Applied {
		t.Fatal("a cancelled apply installed the release")
	}
	if len(f.host.mkdirs) != 0 || len(f.host.chowns) != 0 {
		t.Fatalf("a no wrote %v and %v", f.host.mkdirs, f.host.chowns)
	}
}

// TestAnExistingSettingsDirectoryIsLeftAlone: a re-run reads it, says nothing and
// writes nothing when it is a directory the box's ids already own.
func TestAnExistingSettingsDirectoryIsLeftAlone(t *testing.T) {
	f := newFakes(t)
	sonarr := filepath.Join(f.configPath, "sonarr")
	qbt := filepath.Join(f.configPath, "qbittorrent")
	f.host = &fakeDirHost{existing: map[string]bool{sonarr: true, qbt: true}}
	confirm := f.askWith(true)

	if _, err := f.apply(t); err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if strings.Contains(confirm.before, sonarr) {
		t.Fatalf("the plan offers to write a directory that is there and right:\n%s", confirm.before)
	}
	if len(f.host.mkdirs) != 0 || len(f.host.chowns) != 0 {
		t.Fatalf("an existing directory was written: %v %v", f.host.mkdirs, f.host.chowns)
	}
}

// TestApplyRefusesASettingsDirectoryWithAnotherOwner: a directory an older
// install left root-owned is refused by name before anything in the cluster is
// opened, rather than chowned by apply.
func TestApplyRefusesASettingsDirectoryWithAnotherOwner(t *testing.T) {
	f := newFakes(t)
	sonarr := filepath.Join(f.configPath, "sonarr")
	qbt := filepath.Join(f.configPath, "qbittorrent")
	f.host = &fakeDirHost{
		existing: map[string]bool{sonarr: true, qbt: true},
		owners:   map[string]dirOwner{sonarr: {uid: 0, gid: 0}},
	}
	confirm := f.askWith(true)

	_, err := f.apply(t)
	if err == nil || !strings.Contains(err.Error(), sonarr) || !strings.Contains(err.Error(), "owned by") {
		t.Fatalf("apply = %v, want the wrong-owned directory refused by name", err)
	}
	if confirm.asked {
		t.Fatalf("the plan asked before refusing the directory:\n%s", confirm.before)
	}
	if len(f.host.mkdirs) != 0 || len(f.host.chowns) != 0 {
		t.Fatalf("a wrong-owned directory was written: %v %v", f.host.mkdirs, f.host.chowns)
	}
	if f.rel.upgrades != 0 || f.storeOpens != 0 || len(f.store.applied) != 0 || f.store.nsCreates != 0 {
		t.Fatalf("a refused directory reached the cluster: upgrades=%d stores=%d applied=%v namespaces=%d",
			f.rel.upgrades, f.storeOpens, f.store.applied, f.store.nsCreates)
	}
}

// TestALinkedSettingsDirectoryIsRefused: a link where an app's settings belong is
// never followed and never given away.
func TestALinkedSettingsDirectoryIsRefused(t *testing.T) {
	f := newFakes(t)
	linked := filepath.Join(f.configPath, "sonarr")
	f.host = &fakeDirHost{links: map[string]bool{linked: true}}
	f.askWith(true)

	_, err := f.apply(t)
	if err == nil || !strings.Contains(err.Error(), linked) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("apply = %v, want the link refused by name", err)
	}
	for _, c := range f.host.chowns {
		if c.path == linked {
			t.Fatalf("%s was given away: %v", linked, f.host.chowns)
		}
	}
}

// TestAFailedDirectoryWriteStopsBeforeTheCluster: a host that cannot have the
// directory has nothing installed on it.
func TestAFailedDirectoryWriteStopsBeforeTheCluster(t *testing.T) {
	f := newFakes(t)
	f.host = &fakeDirHost{mkdirErr: errors.New("read-only file system")}
	f.askWith(true)

	_, err := f.apply(t)
	if err == nil || !strings.Contains(err.Error(), f.configPath) {
		t.Fatalf("apply = %v, want the directory named", err)
	}
	if f.rel.upgrades != 0 || len(f.store.applied) != 0 || f.store.nsCreates != 0 {
		t.Fatalf("a failed directory write reached the cluster: upgrades=%d applied=%v namespaces=%d",
			f.rel.upgrades, f.store.applied, f.store.nsCreates)
	}
}

// TestPathsInNodeLeavesTheHostAlone: the kind e2e's paths are inside a node, so
// even the read is skipped.
func TestPathsInNodeLeavesTheHostAlone(t *testing.T) {
	f := newFakes(t)
	f.pathsInNode = true
	f.host = &fakeDirHost{}

	if _, err := f.apply(t); err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if f.host.reads != 0 || len(f.host.mkdirs) != 0 {
		t.Fatalf("--paths-in-node read %d paths and made %v", f.host.reads, f.host.mkdirs)
	}
}

// TestAMissingDirectoryAloneIsWork: the release has nothing to change, and the
// directory is still a write: a run is not a no-op for it, and it is no Helm
// revision either.
func TestAMissingDirectoryAloneIsWork(t *testing.T) {
	f := newFakes(t)
	sonarr := filepath.Join(f.configPath, "sonarr")
	f.host = &fakeDirHost{existing: map[string]bool{
		filepath.Join(f.configPath, "qbittorrent"): true,
		sonarr: true,
	}}
	if _, err := f.apply(t); err != nil {
		t.Fatalf("first apply: %v\n%s", err, f.out)
	}
	upgrades := f.rel.upgrades
	delete(f.host.existing, sonarr)
	f.out.Reset()

	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("second apply: %v\n%s", err, f.out)
	}
	if strings.Contains(f.out.String(), "nothing to change") {
		t.Fatalf("a missing directory was reported as nothing to change:\n%s", f.out)
	}
	if res.Applied || f.rel.upgrades != upgrades {
		t.Fatalf("a directory made %d Helm write(s), want none", f.rel.upgrades-upgrades)
	}
	if got := strings.Join(f.host.mkdirs, " "); got != sonarr {
		t.Fatalf("made %q, want only the missing directory", got)
	}
	if !strings.Contains(f.out.String(), "1 made") {
		t.Fatalf("the run does not say it made the directory:\n%s", f.out)
	}
}
