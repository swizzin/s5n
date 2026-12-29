// Package apply is the write half of `box migrate`: it adopts a source into an
// installed seedbox. Every step refuses before it writes -- plan and seedbox read,
// problems collected, configs staged and checked, one confirm -- and no app's
// Write runs until every Check passed, so one uncovered path stops the migration
// before its first write (docs/box.md, "Shown before it's done"). The source is
// never written: the copy is what the release runs, and the source stays the
// rollback. Only runner.go talks to a cluster, through a clientset a fake drives.
package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/migrate/carry"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/space"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/wiring"
)

// ErrCancelled says the operator answered no, or could not be asked. Nothing
// has been written at that point: the confirm is the last read-only step.
var ErrCancelled = errors.New("cancelled")

// Env is everything apply touches outside the plan directory, injected so every
// refusal and every write is testable without a cluster or an installed box.
type Env struct {
	// ConfigRoot and DataRoot are the grant's two host paths: an instance's
	// directory goes under the first, renames happen in the second.
	ConfigRoot, DataRoot string
	// Mounts are the grant's extra mounts, by name and host path, which a plan's
	// extra data roots must match.
	Mounts map[string]string
	// Configs holds one config tree per app, as the snapshot carries them; the
	// plan's `config:` is informational, since apply never reads the source host.
	Configs string
	// PUID and PGID own everything staged: the pod's user is not box's.
	PUID, PGID int
	// Chown hands a staged path to the seedbox's user, never following a link
	// (own.go). Nil means the staged tree's own Lchown, which is what box runs.
	Chown func(path string, uid, gid int) error
	// Disk answers the room question (carry.go); nil means the host's own.
	Disk space.Disk
	// HostID is this host's machine-id, which a snapshot's record by reference is
	// only used against: a directory at the same path on another host is another
	// tree. Empty when box could not read one, and no reference is used.
	HostID string
	// RunningNewApps reports planned apps the new box still runs, for rollback.
	// Nil means rollback cannot check the cluster and does not claim it did.
	RunningNewApps func(context.Context) ([]string, error)
	// StopNewApps stops apps RunningNewApps named; nil refuses while any runs.
	StopNewApps func(context.Context, []string) error
	// RestartUnits are the source units rollback should suggest starting, nginx
	// last for swizzin; nil derives them from the plan's app names.
	RestartUnits []string
	// Bulk is the rest of a full carry's config, staged once from the snapshot
	// rather than extracted beside the checks; nil means Configs is all of it.
	Bulk Bulk
	// Targets is where every instance answers inside the release (chart.go,
	// Targets).
	Targets map[string]rewrite.Endpoint
	// Run executes a tool inside an app's pinned image. nil when this caller
	// cannot run one: the one rewriter that needs it (Plex) then refuses with
	Run rewrite.Runner
	// Login is the box login, empty before the install has asked for it (#575).
	Login string
	// ResetsPasswords says the release can give an account a new password (#575).
	ResetsPasswords bool
	// Enabled reports whether the seedbox already switches an instance on.
	Enabled func(instance string) bool
	// Owned is the release's wiring ownership record. nil on a run that only
	// wants the files moved (the tests, and a box whose migration cannot seed
	Owned OwnedStore
	// Secret is the release Secret, where each app's own API key is written so
	Secret KeyStore
	// Values turns an instance on in the seedbox's files.
	Values ValuesEditor
	// Confirm shows the summary and asks the one question; nil is refused, and
	// unattended runs say --yes, which cmd/box turns into an answering Confirm.
	Confirm func(summary Summary) (bool, error)
	// Catalog is the chart release's app names: applying into a chart without a
	// planned app is a refusal before the first write.
	Catalog []string
	// Image is the release's image for an app ("" when it has none), for the
	// confirm's version column (versions.go); nil leaves every row `?`.
	Image func(app string) string
	// Rehearsal applies a rehearsal snapshot: the release is locked, data is
	// neither adopted nor renamed, and a rewriter that would act on the network
	Rehearsal bool
	// deferred is Survey's mode: an app needing its own image is checked after the
	// install. Its row carries InstanceSummary.Deferred.
	deferred bool
}

// ValuesEditor turns one instance on in the seedbox's files. It writes
// apps.<app>.enabled and the instance's name under apps.<app>.run -- the values'
// keys (internal/seedbox) -- and adds the grant's instance entry, since what runs
// is the user's and which instances exist is root's. From the plan's entry it carries DownloadCategory, the
// torrents' existing category (empty when the source said nothing and the
// instance gets its own), and MediaServer, the server a Seerr signs in to.
type ValuesEditor interface {
	Enable(instance string, app plan.App) error
}

// Summary is everything the operator sees before anything moves.
type Summary struct {
	// Instances are the plan's apps, sorted by name.
	Instances []InstanceSummary
	// Renames and MediaRenames are the data and library renames (plan.Data).
	Renames      []string
	MediaRenames []string
	// Roots are each data root as host path -> container path, with the note an
	// extra mount carries.
	Roots []DataRoot
	// HomeRenames are the folders the run moves out of an app's home into the
	// data root, as `~/Ace to /data/sync/Ace`.
	HomeRenames []string
	// HomeMoves are the plan's explicit homeMoves, as `from to to`, absolute.
	HomeMoves []string
	// HomeLink is the ~/data symlink a home-move plan creates: link path and target.
	HomeLink string
	// Repoints are the stored path rules a home move repoints, as `from to to`.
	Repoints []string
	// Defaults are the plan's own decisions (plan.Defaults), never silent: the
	// confirm names every one.
	Defaults []string
	// Outside are the source's workloads box has no app for.
	Outside []string
	// Rehearsal says nothing leaves the box and no data is renamed.
	Rehearsal bool
	// Stopped is how many torrents this run writes stopped.
	Stopped int
	// DefaultRules is Defaults in a form a grouped screen counts by.
	DefaultRules []plan.Default
	// Carried are the notes about what each staged config holds.
	Carried []Carried
}

// DataRoot is one adopted host root and where the apps see it.
type DataRoot struct {
	Host      string
	Container string
	// Copy says an import there is a copy, not a hardlink: the root is on
	// another filesystem.
	Copy bool
	// Why is the widened-root line, when the primary root widened.
	Why string
}

// Carried is one app's note about what its staged config holds.
type Carried struct {
	App  string
	Note string
}

// InstanceSummary is one app's part of the summary.
type InstanceSummary struct {
	App     string
	Staged  Staged
	Changes []rewrite.Change
	Notes   []string
	SignIn  []string
	// Left are the values box will not touch, with reasons; they stop nothing, so
	// they are shown before the confirm.
	Left []rewrite.Left
	// Accounts are the account rows renamed to box's (rewrite.Account).
	Accounts []rewrite.Account
	// Enable says this run switches the instance on.
	Enable bool
	// Keys are the release Secret's key names kept, never their values.
	Keys []string
	// Token is the release Secret's name for the Plex token, on the Plex row only.
	Token string
	// Owned are the connections that will be adopted by id.
	Owned []rewrite.Owned
	// Stopped is how many stored objects this run writes stopped.
	Stopped int
	// Deferred is the sentence a pre-install pass left instead of a check.
	Deferred string
	// Carry is what this run stages of a config that is more than its state.
	Carry string
	// Short names the numbers when the run carries less than the plan says for
	// lack of room; the confirm owes the operator that.
	Short string
	// Version is the source's image against this release's (versions.go).
	Version AppVersion
}

// Lines renders the summary as rows in reading order: changes, what box leaves,
// renames, switches, keys, adoptions, defaults, leftovers.
func (s Summary) Lines() []string {
	var rows []string
	if s.Rehearsal {
		rows = append(rows, "rehearsal: nothing leaves this box, and no data is renamed")
	}
	for _, in := range s.Instances {
		if in.Staged.Files > 0 {
			rows = append(rows, fmt.Sprintf("%s: copy %d files, %s", in.App, in.Staged.Files, bytesText(in.Staged.Bytes)))
		}
		if in.Carry != "" {
			rows = append(rows, fmt.Sprintf("%s: carries %s", in.App, in.Carry))
		}
		if in.Short != "" {
			rows = append(rows, in.Short)
		}
		if in.Deferred != "" {
			rows = append(rows, fmt.Sprintf("%s: %s", in.App, in.Deferred))
		}
		for _, c := range in.Changes {
			rows = append(rows, fmt.Sprintf("%s: %s %s %s %d", in.App, c.File, c.Where, c.What, c.Count))
		}
		for _, a := range in.Accounts {
			rows = append(rows, fmt.Sprintf("%s: account %q becomes %s, box's own; sign in through the box login", in.App, a.From, a.To))
		}
		for _, n := range in.Notes {
			rows = append(rows, fmt.Sprintf("%s: note: %s", in.App, n))
		}
	}
	for _, c := range s.Carried {
		rows = append(rows, c.App+": "+c.Note)
	}
	for _, in := range s.Instances {
		for _, l := range in.Left {
			rows = append(rows, fmt.Sprintf("%s: left as it is: %s (%s)", in.App, l.What, l.Why))
		}
	}
	rows = append(rows, dataRootLines(s.Roots)...)
	for _, r := range s.Renames {
		rows = append(rows, "data: rename "+r)
	}
	for _, r := range s.MediaRenames {
		rows = append(rows, "data: rename media/"+r)
	}
	for _, r := range s.HomeRenames {
		rows = append(rows, "folders: rename "+r)
	}
	for _, r := range s.HomeMoves {
		rows = append(rows, "home: rename "+r)
	}
	if s.HomeLink != "" {
		rows = append(rows, "home: link "+s.HomeLink)
	}
	for _, r := range s.Repoints {
		rows = append(rows, "repoint: "+r)
	}
	if s.Stopped > 0 {
		rows = append(rows, fmt.Sprintf("%d torrents written stopped", s.Stopped))
	}
	for _, in := range s.Instances {
		if in.Enable {
			rows = append(rows, "enable: "+in.App)
		}
	}
	for _, in := range s.Instances {
		for _, key := range in.Keys {
			rows = append(rows, fmt.Sprintf("%s: keep its API key (%s)", in.App, key))
		}
		if in.Token != "" {
			// Not an app's own key: the server token every Plex-dependent app
			// reads. Named as the token, never printed.
			rows = append(rows, fmt.Sprintf("%s: keep its Plex token (%s)", in.App, in.Token))
		}
	}
	for _, in := range s.Instances {
		for _, o := range in.Owned {
			rows = append(rows, fmt.Sprintf("%s: adopt %s %q (id %s) for %s", in.App, o.Kind, o.Name, ownedID(o), o.Target))
		}
	}
	for _, d := range s.Defaults {
		rows = append(rows, "default: "+d)
	}
	for _, o := range s.Outside {
		rows = append(rows, "not migrated: "+o)
	}
	return rows
}

// dataRootLabel names one root row the way the report and the confirm read it.
func dataRootLabel(root DataRoot) string {
	if root.Container == "/data" {
		return "root"
	}
	return "mount " + strings.TrimPrefix(root.Container, "/data/")
}

// dataRootFacts are the facts one root row carries after the label.
func dataRootFacts(root DataRoot) []string {
	facts := []string{root.Host + " → " + root.Container}
	if root.Copy {
		facts = append(facts, "copy on import: hardlinks do not cross filesystems")
	}
	if root.Why != "" {
		facts = append(facts, root.Why)
	}
	return facts
}

// dataRootLines lists each adopted root as host path -> container path, with
// the copy note an extra mount carries and the widened-root line when set.
func dataRootLines(roots []DataRoot) []string {
	var rows []string
	for _, root := range roots {
		line := fmt.Sprintf("data: %s -> %s", root.Host, root.Container)
		if root.Copy {
			line += " (copy on import: hardlinks do not cross filesystems)"
		}
		rows = append(rows, line)
		if root.Why != "" {
			rows = append(rows, "data: "+root.Why)
		}
	}
	return rows
}

// Result is what one run did, for the caller to report and a test to assert.
type Result struct {
	PlanID string
	// Done says an earlier run of this plan finished, so nothing was done.
	Done    bool
	Staged  []Staged
	Reports []rewrite.Report
	Summary Summary
	// Renamed are the data directories this run renamed.
	Renamed []string
	// Moved are the instances this run moved into the config root.
	Moved []string
	// Keys are the release-Secret key names this run wrote, never their values.
	Keys []string
	// Owned are the connections this run seeded into owned.json.
	Owned []rewrite.Owned
	// Enabled are the instances this run switched on.
	Enabled []string
	// Notes are lines the operator learns after the writes.
	Notes []string
}

// problems is one refusal with every problem in it: an operator fixes one page,
// not one line.
type problems struct {
	lead  string
	items []string
}

func (p *problems) Error() string {
	if len(p.items) == 1 {
		return p.lead + ": " + p.items[0]
	}
	return p.lead + ":\n  " + strings.Join(p.items, "\n  ")
}

// migration is one run's state: plan, environment, staging and the record.
type migration struct {
	p   *plan.Plan
	env Env
	id  string
	// root is the config root opened once for the whole run: staging, the record and
	// the move into place are all named inside it, so a .box swapped for a link
	// cannot steer a create, a write or a rename out of the tree.
	root *safefs.Anchor
	// dir is `<config>/.box/migrate/<plan-id>` on the host, name the same
	// directory inside root: staging is one app's copy in it.
	dir  string
	name string
	st   *State
	res  Result
	// checks is every app's Check report, which Write is held to.
	checks map[string]rewrite.Report
	// deferred are the apps whose rewriter needs the app's image, checked later.
	deferred map[string]bool
	// carry is what this run stages of a config that is more than its state,
	// settled before the first byte.
	carry map[string]carryDecision
	// keys are the API keys read from the staged copies; keyNames is for the
	// summary.
	keys     []keptKey
	keyNames []string
	// journal is the load of this run's move journal; journalPath is where it
	// lives, fixed for the whole run. Plans without homeMoves have neither.
	journal     *Journal
	journalPath string
}

// open anchors the run on its config root, which it works in until close.
func (m *migration) open() error {
	config, err := openRoot(m.env.ConfigRoot, m.env)
	if err != nil {
		return err
	}
	m.root = config
	m.dir = stateDir(m.env.ConfigRoot, m.id)
	m.name = stateName(m.id)
	return nil
}

// close releases the root the run worked in.
func (m *migration) close() {
	if m.root != nil {
		m.root.Close()
		m.root = nil
	}
}

// Run performs steps 2 to 10. A plan whose steps are recorded returns Done
// untouched, so a second run is a no-op, not a re-rename.
func Run(ctx context.Context, p *plan.Plan, planBytes []byte, env Env) (Result, error) {
	res := Result{PlanID: PlanID(planBytes)}
	if env.Confirm == nil {
		return res, errors.New("no confirm: migrate shows every change and asks once before it writes, so a run without a way to ask is not a run")
	}
	m := &migration{p: p, env: env, id: PlanID(planBytes), checks: map[string]rewrite.Report{}, deferred: map[string]bool{}}
	m.res.PlanID = m.id
	if err := finishRollback(p, m.id, env); err != nil {
		return res, err
	}
	if err := Preflight(p, planBytes, env); err != nil {
		return res, err
	}
	if err := m.open(); err != nil {
		return res, err
	}
	defer m.close()
	st, err := loadState(m.root, m.name)
	if err != nil {
		return res, err
	}
	st.Plan = PlanDigest(planBytes)
	m.st = st
	if st.Finished() {
		res.Done = true
		return res, nil
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if err := m.stage(ctx); err != nil {
		return m.res, err
	}
	if err := m.check(ctx); err != nil {
		return m.res, err
	}
	if err := m.readKeys(); err != nil {
		return m.res, err
	}
	if err := m.show(); err != nil {
		return m.res, err
	}
	defer say.Unbroken()()
	if err := m.initJournal(); err != nil {
		return m.res, err
	}
	if st.RolledBack {
		st.RolledBack = false
		if err := saveState(m.root, m.name, st); err != nil {
			return m.res, err
		}
	}
	if err := m.write(ctx); err != nil {
		return m.res, err
	}
	if err := m.own(); err != nil {
		return m.res, err
	}
	if err := m.executeMoves(); err != nil {
		return m.res, err
	}
	if err := m.move(); err != nil {
		return m.res, err
	}
	if err := m.keepKeys(ctx); err != nil {
		return m.res, err
	}
	if err := m.adoptOwned(ctx); err != nil {
		return m.res, err
	}
	if err := m.enable(); err != nil {
		return m.res, err
	}
	m.cleanStaging()
	return m.res, nil
}

// StoppedBeforeWrite reports an error returned before the first write outside
// staging -- a preflight refusal or a Check gap -- which is the only case where
func StoppedBeforeWrite(err error) bool {
	var p *problems
	return errors.As(err, &p)
}

// Preflight is step 1: every problem found together, writing nothing.
func Preflight(p *plan.Plan, planBytes []byte, env Env) error {
	if p == nil {
		return errors.New("no plan: migrate applies a plan written by `box migrate discover`")
	}
	items, err := preflight(p, planBytes, env)
	if err != nil {
		return err
	}
	if len(items) > 0 {
		return &problems{lead: "this plan cannot be applied to this seedbox", items: items}
	}
	return nil
}

// openRoot opens a host directory as the root a pass works in: for a run, one the
// seedbox's user or root owns; for a survey, box's own private directory beside the
// snapshot, where nothing is the seedbox's yet (surveyEnv).
func openRoot(dir string, env Env) (*safefs.Anchor, error) {
	if env.deferred {
		return safefs.OpenAnchor(dir)
	}
	return safefs.OpenOwned(dir, env.PUID)
}

// preflight is every check, writing nothing. The two roots are opened as the run
// opens them, so a config root that is a link, or one somebody else owns, is a
// refusal before the first read rather than a surprise after the question.
func preflight(p *plan.Plan, planBytes []byte, env Env) ([]string, error) {
	id := PlanID(planBytes)
	if items := preflightHomes(p, env); len(items) > 0 {
		return items, nil
	}
	config, err := openRoot(env.ConfigRoot, env)
	if err != nil {
		if !isDir(env.ConfigRoot) {
			return []string{fmt.Sprintf("storage.config.path %s is not a directory: migrate adopts into the config root an installed seedbox already has, so run `box configure` first", env.ConfigRoot)}, nil
		}
		return []string{err.Error()}, nil
	}
	defer config.Close()
	var items []string
	st, err := loadState(config, stateName(id))
	if err != nil {
		return nil, err
	}
	if err := otherPlan(config, id, PlanDigest(planBytes)); err != nil {
		items = append(items, err.Error())
	}
	data, derr := dataRoot(p, env)
	if derr != nil {
		items = append(items, derr.Error())
	}
	if data != nil {
		defer data.Close()
	}
	items = append(items, preflightMounts(p, env)...)
	items = append(items, preflightData(p, env, st, data)...)
	items = append(items, preflightHome(p, env, st, data)...)
	moveItems, merr := preflightMoves(p, planBytes, env, data, config)
	if merr != nil {
		return nil, merr
	}
	items = append(items, moveItems...)
	for _, name := range planApps(p) {
		items = append(items, preflightApp(p, env, st, config, name)...)
	}
	return items, nil
}

// dataRoot opens the data root a plan renames in, or nothing when it renames nothing:
// a rehearsal moves no data, so it needs no root.
func dataRoot(p *plan.Plan, env Env) (*safefs.Anchor, error) {
	primary := p.PrimaryData()
	if primary == nil || env.Rehearsal {
		return nil, nil
	}
	if !sameRoot(env.DataRoot, primary.Root) {
		return nil, fmt.Errorf("data.root is %s and this seedbox's storage.data.path is %s: a migration adopts the data where it is, so the plan's root has to be the grant's path", primary.Root, env.DataRoot)
	}
	data, err := openRoot(env.DataRoot, env)
	if err != nil {
		if len(p.HomeMoves) > 0 {
			if _, statErr := os.Lstat(env.DataRoot); errors.Is(statErr, os.ErrNotExist) {
				// A fresh swizzin host's target root is created by the home-move
				// step after the confirm; preflight checks it as absent.
				return nil, nil
			}
		}
		return nil, fmt.Errorf("storage.data.path %s is not a directory migrate can rename in: %w", env.DataRoot, err)
	}
	return data, nil
}

// sameRoot reports whether two names are one directory: the install answers a host path
// through a link with the directory it really names, and a plan carries the source's
// name for the same data.
func sameRoot(a, b string) bool {
	if path.Clean(a) == path.Clean(b) {
		return true
	}
	at, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	other, err := filepath.EvalSymlinks(b)
	return err == nil && at == other
}

// preflightData checks the two directories a rename moves, and the library's own,
// naming each inside the data root's handle: a path the plan's user could have
// pointed elsewhere is never what is checked.
// preflightHomes refuses a host path box must not mount into apps: a login
// home or a directory holding credentials, in the plan or in this seedbox's
// grant. Plan validation refuses the plan's roots too; this checks the grant's
// paths before the run reaches staging.
func preflightHomes(p *plan.Plan, env Env) []string {
	var items []string
	seen := map[string]bool{}
	add := func(label, path string) {
		if path == "" || seen[path] {
			return
		}
		if problem := homeguard.Problem(path); problem != "" {
			seen[path] = true
			items = append(items, fmt.Sprintf("%s %s %s", label, path, problem))
		}
	}
	add("storage.config.path", env.ConfigRoot)
	add("storage.data.path", env.DataRoot)
	for _, name := range sortedMountMap(env.Mounts) {
		add("data mount "+name, env.Mounts[name])
	}
	for _, d := range p.Data {
		if d.Mount == "" {
			add("data.root", d.Root)
		} else {
			add("data mount "+d.Mount, d.Root)
		}
	}
	return items
}

// preflightMounts checks every extra root against the grant's mounts: adopting
// onto an installed box needs the mount already granted, with the same name and
// path. A survey before an install has no box yet, so the install grants them.
func preflightMounts(p *plan.Plan, env Env) []string {
	if env.deferred {
		return nil
	}
	var items []string
	for _, d := range p.Data {
		if d.Mount == "" {
			continue
		}
		have, ok := env.Mounts[d.Mount]
		if ok && sameRoot(have, d.Root) {
			continue
		}
		items = append(items, mountRefusal(d.Mount, d.Root, env.Mounts))
	}
	return items
}

// sortedMountMap is the grant's mount names in one order.
func sortedMountMap(m map[string]string) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// mountRefusal names a configure command that the installed box accepts. A
// volume's path never changes in place, so a grant already holding the name at
// another path has to drop it in one run and add it in the next; a directory
// already granted under another name is dropped and renamed in one run.
func mountRefusal(name, root string, mounts map[string]string) string {
	base := fmt.Sprintf("data mount %s is %s", name, root)
	if old, ok := mounts[name]; ok {
		first := "--mount " + name + "="
		others := []string{}
		for _, other := range sortedMountMap(mounts) {
			if other != name && sameRoot(mounts[other], root) {
				others = append(others, "--mount "+other+"=")
			}
		}
		next := append(others, "--mount "+name+"="+root)
		return fmt.Sprintf("%s and this seedbox already grants %s as %s: run `sudo box configure %s`, then `sudo box configure %s`",
			base, old, name, first, strings.Join(next, " "))
	}
	var conflicts []string
	for _, other := range sortedMountMap(mounts) {
		if sameRoot(mounts[other], root) {
			conflicts = append(conflicts, "--mount "+other+"=")
		}
	}
	if len(conflicts) > 0 {
		cmd := strings.Join(append(conflicts, "--mount "+name+"="+root), " ")
		return fmt.Sprintf("%s and this seedbox already grants %s as another mount: run `sudo box configure %s`",
			base, root, cmd)
	}
	return fmt.Sprintf("%s and this seedbox has no grant mount with that name and path: run `sudo box configure --mount %s=%s`",
		base, name, root)
}

func preflightData(p *plan.Plan, env Env, st *State, data *safefs.Anchor) []string {
	d := p.PrimaryData()
	if d == nil || data == nil {
		return nil
	}
	var items []string
	for _, pair := range [][2]string{{d.Downloads, plan.DownloadsDir}, {d.Media, plan.MediaDir}} {
		from, to := pair[0], pair[1]
		if from == "" {
			// The source had no such directory: nothing to rename.
			continue
		}
		if has(st.Renamed, from) {
			// An earlier run made the rename; the source name is gone by design.
			continue
		}
		if from == to {
			// No rename: a fresh data root may get this directory from a home
			// move after the confirm.
			continue
		}
		if !rootIsDir(data.Root(), from) {
			if rootExists(data.Root(), to) {
				// A rename an earlier run made without recording it: renameData
				// records it as done.
				continue
			}
			if homeMoveSupplies(p, env, filepath.Join(env.DataRoot, filepath.FromSlash(from))) {
				continue
			}
			items = append(items, fmt.Sprintf("data: %s is not a directory: the plan says the source downloaded into %s under %s", data.Path(from), from, env.DataRoot))
			continue
		}
		if !rootExists(data.Root(), to) {
			continue
		}
		// Only a target holding a file is the operator's data; an empty box-made
		// directory is removed by the rename.
		if empty, err := rootEmptyTree(data.Root(), to); err != nil || !empty {
			items = append(items, fmt.Sprintf("data: %s already exists and is not empty, and %s has to become %s: move its contents into %s by hand first",
				data.Path(to), from, to, data.Path(from)))
		}
	}
	// The library's own directories: one rename each, inside the media
	// directory, which moves this run carried out or not.
	for _, pair := range d.MediaRenames() {
		if has(st.Renamed, mediaKey(pair[0])) {
			continue
		}
		from, to, ok := mediaRename(data.Root(), d, pair)
		if !ok {
			if rootExists(data.Root(), to) {
				// A rename an earlier run made without recording it.
				continue
			}
			if !homeMoveSupplies(p, env, filepath.Join(env.DataRoot, filepath.FromSlash(from))) {
				items = append(items, fmt.Sprintf("data: %s is not a directory: the plan says %s becomes media/%s, so name the directory the source's library has",
					data.Path(from), pair[0], pair[1]))
			}
			continue
		}
		if !rootExists(data.Root(), to) {
			continue
		}
		if empty, err := rootEmptyTree(data.Root(), to); err != nil || !empty {
			items = append(items, fmt.Sprintf("data: %s already exists and is not empty, and %s has to become %s: move its contents into %s by hand first",
				data.Path(to), from, to, data.Path(from)))
		}
	}
	return items
}

// preflightApp checks one instance: that this box can rewrite the app at all,
// that the seedbox is not already running it, that its source config is there,
func preflightApp(p *plan.Plan, env Env, st *State, config *safefs.Anchor, name string) []string {
	app := p.Apps[name]
	catalog := CatalogApp(name, env.Catalog)
	if catalog == "" {
		return []string{fmt.Sprintf("apps.%s: no app in this chart's catalog is named that (the catalog has %s)", name, strings.Join(env.Catalog, ", "))}
	}
	var items []string
	if _, ok := rewrite.For(catalog); !ok {
		items = append(items, fmt.Sprintf("apps.%s: this box has no rewriter for %s, so its config cannot be rewritten (it has %s); a plan naming an app box cannot read cannot be applied",
			name, catalog, strings.Join(rewrite.Apps(), ", ")))
	}
	if _, ok := keyed(catalog); ok && env.Secret == nil && !env.deferred {
		items = append(items, fmt.Sprintf("apps.%s: %s keeps its API key in its own config, and this run has no release Secret to keep that key in", name, catalog))
	}
	if NeedsRunner(catalog) && env.Run == nil && !env.deferred {
		items = append(items, fmt.Sprintf("apps.%s: %s's rewriter runs a tool from the app's own pinned image, and this run has no way to start one", name, catalog))
	}
	src := filepath.Join(env.Configs, name)
	if !isDir(src) {
		items = append(items, fmt.Sprintf("apps.%s: the snapshot holds no config for %s (%s is not a directory); apply rewrites the configs the snapshot carries, and the plan says the source kept them at %s", name, name, src, app.Config))
	}
	dst := filepath.Join(env.ConfigRoot, name)
	if !has(st.Moved, name) {
		if env.Enabled != nil && env.Enabled(name) {
			items = append(items, fmt.Sprintf("apps.%s: %s is already installed; migrate adopts only into apps that are off. Run `box configure` with %s off and apply again", name, name, name))
		}
		if rootExists(config.Root(), name) {
			if empty, err := rootEmptyDir(config.Root(), name); err != nil || !empty {
				items = append(items, fmt.Sprintf("apps.%s: %s is not empty; the plan moves %s's config there, so move what is in it first", name, dst, name))
			}
		}
	}
	if ep, ok := env.Targets[name]; !ok || ep.Port == 0 {
		items = append(items, fmt.Sprintf("apps.%s: the release has no endpoint for it, so its own port and URL base cannot be set", name))
	}
	return items
}

// trimmed reports whether an app's config is more than its state, so a pass that
// counts it instead of staging it leaves its check nothing to read.
func trimmed(app string) bool {
	_, ok := carry.For(app, true)
	return ok
}

// NeedsRunner reports whether an app's rewriter can only work with a runner:
// app. Preflight refuses a plan naming one on a run that cannot start images,
func NeedsRunner(app string) bool {
	r, ok := rewrite.For(app)
	if !ok {
		return false
	}
	u, ok := r.(rewrite.RunnerUser)
	return ok && u.NeedsRunner()
}

// planApps is the plan's instance names, sorted.
func planApps(p *plan.Plan) []string {
	out := make([]string, 0, len(p.Apps))
	for name := range p.Apps {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// stage is step 2: the whole of every source config directory, verbatim, into
// the staging tree; less, for an app whose config is more than its state, when
// this run finds no room for the whole of it (carry.go).
func (m *migration) stage(ctx context.Context) error {
	if err := m.root.Root().MkdirAll(m.name, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", m.dir, m.root.Err(m.name, err))
	}
	if err := m.decideCarry(); err != nil {
		return err
	}
	for _, name := range planApps(m.p) {
		if err := ctx.Err(); err != nil {
			return err
		}
		dst := m.stagingName(name)
		if err := m.root.Root().RemoveAll(dst); err != nil {
			return fmt.Errorf("clear %s: %w", m.staging(name), m.root.Err(dst, err))
		}
		src := filepath.Join(m.env.Configs, name)
		staged, err := m.copyInto(name, dst, src)
		if err != nil {
			return fmt.Errorf("stage %s from %s: %w", name, src, err)
		}
		staged.App = name
		m.res.Staged = append(m.res.Staged, staged)
	}
	return nil
}

// copyInto is the copy one pass makes: a run stages what the release will run
// and owns it as the seedbox's user; a Survey pass only measures the same bytes,
// and the tree it counts is thrown away.
//
// Two apps are copied less than their whole config: one whose config is more than
// its state, whose staged copy is the tree this run decided it can hold
// (carry.go), and -- for the pass before an install -- the same app measured by a
// walk rather than copied, because a library of covers is tens of gigabytes and
// that pass stages into a working directory it removes.
func (m *migration) copyInto(name, dst, src string) (Staged, error) {
	app := m.appOf(name)
	d := m.carryOf(name)
	scope, trimmed := carry.For(app, d.Full)
	if m.env.deferred {
		if !trimmed {
			return measureTree(m.root, dst, src)
		}
		if d.From != "" {
			// A copy by reference is counted from the record: the tree stays where
			// it is until the box exists, so this pass writes nothing of it.
			return m.referenceSize(name)
		}
		// The pass before an install stages nothing for this app: its check
		if m.env.Bulk != nil {
			return m.env.Bulk.Measure(name)
		}
		return measureState(m.root, dst, src, app, scope)
	}
	if !trimmed {
		return copyTree(m.root, dst, src, m.env.PUID, m.env.PGID)
	}
	if d.From != "" {
		// The snapshot carried the state; the tree streams in from where the read
		// left it, which is this host.
		return stageFromSource(m.root, dst, src, d.From, app, m.env.PUID, m.env.PGID)
	}
	if d.Full && m.env.Bulk != nil {
		// The whole of it, once, out of the snapshot: the bulk was never
		return m.env.Bulk.Stage(name, m.root, dst, m.env.PUID, m.env.PGID)
	}
	return stageState(m.root, dst, src, app, scope, m.env.PUID, m.env.PGID)
}

// staging is one instance's staged config directory on the host, which is what a
// rewriter is handed and what a message prints.
func (m *migration) staging(name string) string { return filepath.Join(m.dir, name) }

// stagingName is the same directory inside the run's config root.
func (m *migration) stagingName(name string) string { return path.Join(m.name, name) }

// check is step 3: every app's Check pass, all of them, before any Write. A
// Survey pass (before the install) leaves the apps whose rewriter runs the app's
// own image to the run after it; every other app is checked here exactly as it
// is there.
func (m *migration) check(ctx context.Context) error {
	var items []string
	for _, name := range planApps(m.p) {
		if err := ctx.Err(); err != nil {
			return err
		}
		app := CatalogApp(name, m.env.Catalog)
		rw, ok := rewrite.For(app)
		if !ok {
			return fmt.Errorf("apps.%s: no rewriter for %s", name, app)
		}
		if m.env.deferred && (NeedsRunner(app) || trimmed(app)) {
			// A check through the app's image has no image here, and one over a
			// trimmed config has no bytes: this pass counts that tree, it does not
			// stage it. Both read the run after the install.
			m.deferred[name] = true
			continue
		}
		rep, err := rw.Check(ctx, m.input(name))
		if err != nil {
			return fmt.Errorf("check %s: %w", name, err)
		}
		rep.App = name
		m.checks[name] = rep
		m.res.Reports = append(m.res.Reports, rep)
		items = append(items, settleItems(rep)...)
	}
	if len(items) > 0 {
		return &problems{
			lead:  "the plan does not settle everything these configs say, and nothing has been written outside " + m.dir,
			items: items,
		}
	}
	return nil
}

// settleItems is every gap and unclassified address one report found, each with
// the plan key that would settle it.
func settleItems(rep rewrite.Report) []string {
	var items []string
	for _, u := range rep.Uncovered {
		where := u.App
		if u.File != "" {
			where += " " + u.File
		}
		if u.Key != "" {
			where += " " + u.Key
		}
		items = append(items, fmt.Sprintf("%s: %s no rule covers; add a rule for %s to apps.%s.paths", where, u.Path, u.Path, u.App))
	}
	for _, a := range rep.Unclassified {
		items = append(items, fmt.Sprintf("%s: %s:%d no host rule settles; add {host: %s, port: %d, app: <instance>} or {host: %s, leave: true} to hosts",
			addressWhere(a), a.Host, a.Port, a.Host, a.Port, a.Host))
	}
	return items
}

// addressWhere names one unclassified address' place.
func addressWhere(a rewrite.Address) string {
	where := a.App
	if a.File != "" {
		where += " " + a.File
	}
	if a.Where != "" {
		where += " " + a.Where
	}
	return where
}

// input is what one app's rewriter gets: the staged directory, the plan, the
// endpoints and the runner.
func (m *migration) input(name string) rewrite.Input {
	return rewrite.Input{
		App:   name,
		Dir:   m.staging(name),
		Login: m.env.Login,

		ResetsPasswords: m.env.ResetsPasswords,

		Plan:      m.p,
		Targets:   m.env.Targets,
		Runs:      CatalogRuns(m.p, m.env.Catalog),
		Run:       m.env.Run,
		Rehearsal: m.env.Rehearsal,
	}
}

// show is step 4: the summary, and the one question.
func (m *migration) show() error {
	m.res.Summary = m.summary()
	ok, err := m.env.Confirm(m.res.Summary)
	if err != nil {
		return err
	}
	if !ok {
		return ErrCancelled
	}
	return nil
}

// summary is the whole change, from the Check reports: nothing here reads a
// file, so the operator's review is of what apply is about to do.
func (m *migration) summary() Summary {
	s := Summary{
		Outside:      append([]string(nil), m.p.Outside...),
		Defaults:     m.p.Defaults(),
		DefaultRules: m.p.DefaultRules(),
		Rehearsal:    m.env.Rehearsal,
	}
	s.Roots = planRoots(m.p.Data)
	for _, name := range planApps(m.p) {
		if note, _ := m.carried(name); note != "" {
			s.Carried = append(s.Carried, Carried{App: name, Note: note})
		}
	}
	// A rehearsal renames nothing (renameData), so its rows say what the real
	if primary := m.p.PrimaryData(); primary != nil {
		for _, pair := range primary.Renames() {
			if has(m.st.Renamed, pair[0]) {
				continue
			}
			s.Renames = append(s.Renames, pair[0]+" to "+pair[1])
		}
		for _, pair := range primary.MediaRenames() {
			if has(m.st.Renamed, mediaKey(pair[0])) {
				continue
			}
			s.MediaRenames = append(s.MediaRenames, pair[0]+" to "+pair[1])
		}
	}
	for _, r := range homeRenames(m.p) {
		if has(m.st.Renamed, r.Key) {
			continue
		}
		s.HomeRenames = append(s.HomeRenames, "~/"+r.Name+" to "+r.InBox)
	}
	for _, move := range m.p.HomeMoves {
		if move.Absent || has(m.st.Renamed, move.From) {
			continue
		}
		s.HomeMoves = append(s.HomeMoves, move.From+" to "+move.To)
	}
	if len(m.p.HomeMoves) > 0 {
		if home, err := OwnerHome(m.p); err == nil {
			if primary := m.p.PrimaryData(); primary != nil {
				s.HomeLink = filepath.Join(home, "data") + " to " + primary.Root
			}
		}
		s.Repoints = append(s.Repoints, homeMoveRepoints(m.p)...)
	}
	for _, name := range planApps(m.p) {
		rep := m.checks[name]
		in := InstanceSummary{
			App:      name,
			Changes:  rep.Changes,
			Accounts: rep.Accounts,
			Notes:    rep.Notes,
			SignIn:   rep.SignIn,
			Left:     rep.Left,
			Owned:    rep.Owned,
			Stopped:  rep.Stopped,
			Enable:   !m.alreadyEnabled(name),
		}
		if m.deferred[name] {
			in.Deferred = deferredSentence(CatalogApp(name, m.env.Catalog))
		}
		if _, phrase := m.carried(name); phrase != "" {
			in.Carry = phrase
		}
		in.Version = m.version(name)
		in.Short = m.carryOf(name).Short
		for _, st := range m.res.Staged {
			if st.App == name {
				in.Staged = st
			}
		}
		for _, k := range m.keys {
			if k.instance != name {
				continue
			}
			if k.name == plexTokenKey {
				in.Token = k.name
				continue
			}
			in.Keys = append(in.Keys, k.name)
		}
		s.Instances = append(s.Instances, in)
	}
	for _, rep := range m.checks {
		s.Stopped += rep.Stopped
	}
	return s
}

// planRoots is each data entry as the confirm shows it.
func planRoots(data []plan.Data) []DataRoot {
	var roots []DataRoot
	for _, root := range data {
		if root.Mount == "" {
			roots = append(roots, DataRoot{Host: root.Root, Container: "/data", Why: root.Why})
			continue
		}
		roots = append(roots, DataRoot{Host: root.Root, Container: "/data/" + root.Mount, Copy: true})
	}
	return roots
}

// alreadyEnabled reports whether the seedbox switches an instance on already.
func (m *migration) alreadyEnabled(name string) bool {
	return m.env.Enabled != nil && m.env.Enabled(name)
}

// version is one app's version pair: the image the source ran, from the plan, and
// the image this release runs for it. A chart with no image for the app, or a
// caller with no chart, leaves the row `?` rather than judging a pair it cannot
// read.
func (m *migration) version(name string) AppVersion {
	return appVersion(m.p, name, m.env.Catalog, m.env.Image)
}

// write is step 5: every app's Write pass, held to the report its Check made.
func (m *migration) write(ctx context.Context) error {
	for _, name := range planApps(m.p) {
		if err := ctx.Err(); err != nil {
			return err
		}
		app := CatalogApp(name, m.env.Catalog)
		rw, _ := rewrite.For(app)
		rep, err := rw.Write(ctx, m.input(name))
		if err != nil {
			return fmt.Errorf("rewrite %s: %w", name, err)
		}
		rep.App = name
		if why, same := sameReport(m.checks[name], rep); !same {
			return fmt.Errorf("%s: the write pass changed something its check did not report (%s); nothing else has been rewritten, so the staged copy in %s can be looked at",
				name, why, m.staging(name))
		}
		if err := m.markPassword(name, rep); err != nil {
			return err
		}
		m.res.Notes = appendNotes(m.res.Notes, rep.Notes, m.checks[name].Notes)
	}
	return nil
}

// markPassword records whether the login's account came with its own password (#575).
func (m *migration) markPassword(name string, rep rewrite.Report) error {
	at := m.root.Root()
	for _, file := range []string{release.PasswordMarker, release.AccountsFile} {
		if err := at.Remove(path.Join(m.stagingName(name), file)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("forget whose password %s had: %w", name, m.root.Err(name, err))
		}
	}
	if !rep.KeepsPassword {
		return nil
	}
	marker := path.Join(m.stagingName(name), release.PasswordMarker)
	if err := atomicfile.WriteIn(at, marker, []byte(release.CarriedPassword+"\n"), 0o644); err != nil {
		return fmt.Errorf("record the account %s came with: %w", name, m.root.Err(marker, err))
	}
	return nil
}

// appendNotes adds the notes a Write pass reported and its Check did not: a
// note the confirm already showed, with the app it belongs to, is not printed
// again after the run, and a note only the write could know is.
func appendNotes(into, wrote, checked []string) []string {
	shown := make(map[string]bool, len(checked))
	for _, note := range checked {
		shown[note] = true
	}
	for _, note := range wrote {
		if shown[note] {
			continue
		}
		into = append(into, note)
	}
	return into
}

// sameReport compares a Check and a Write report: the same changes, counted the
func sameReport(check, write rewrite.Report) (string, bool) {
	a, b := flattenChanges(check.Changes), flattenChanges(write.Changes)
	if len(a) != len(b) {
		return fmt.Sprintf("its check reported %d changes and the write made %d", len(a), len(b)), false
	}
	for i := range a {
		if a[i] != b[i] {
			return fmt.Sprintf("the first difference is %q", b[i]), false
		}
	}
	owned := func(rs []rewrite.Owned) []string {
		out := make([]string, 0, len(rs))
		for _, o := range rs {
			out = append(out, fmt.Sprintf("%s %d %s %q %s", o.Kind, o.ID, o.StringID, o.Name, o.Target))
		}
		sort.Strings(out)
		return out
	}
	x, y := owned(check.Owned), owned(write.Owned)
	if strings.Join(x, "\n") != strings.Join(y, "\n") {
		return "the adopted connections differ", false
	}
	if check.Stopped != write.Stopped {
		return fmt.Sprintf("its check counts %d torrents to stop and the write stopped %d", check.Stopped, write.Stopped), false
	}
	accounts := func(rs []rewrite.Account) []string {
		out := make([]string, 0, len(rs))
		for _, a := range rs {
			out = append(out, a.From+" -> "+a.To)
		}
		sort.Strings(out)
		return out
	}
	if got, want := strings.Join(accounts(write.Accounts), "\n"), strings.Join(accounts(check.Accounts), "\n"); got != want {
		return "the accounts it renames differ from the ones its check reported", false
	}
	if check.KeepsPassword != write.KeepsPassword {
		return "the accounts that keep their password differ from the ones its check reported", false
	}
	return "", true
}

// flattenChanges renders changes as one sorted line each, so two reports with
func flattenChanges(changes []rewrite.Change) []string {
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		out = append(out, fmt.Sprintf("%s %s %s %d", c.File, c.Where, c.What, c.Count))
	}
	sort.Strings(out)
	return out
}

// renameData is step 6: the two directories under the data root, renamed to the
// names box's contract uses, and then the library's own directories, renamed to
// the categories the release lays out. A rename is the only write migrate makes
// to the data, and it is a rename because that is what keeps the hardlinks.
//
// Every name is resolved from one handle on the data root: that root is the
// seedbox's user's, so a parent swapped for a link under it would otherwise make
// root rename whatever the link names.
func (m *migration) renameData() error {
	if m.p.PrimaryData() == nil || m.env.Rehearsal {
		// A rehearsal never renames: the source may be live, and the data may
		// not even be on this host.
		return nil
	}
	data, err := safefs.OpenOwned(m.env.DataRoot, m.env.PUID)
	if err != nil {
		return err
	}
	defer data.Close()
	for _, pair := range m.p.PrimaryData().Renames() {
		from, to := pair[0], pair[1]
		if has(m.st.Renamed, from) {
			continue
		}
		if !rootExists(data.Root(), from) && rootExists(data.Root(), to) {
			// A re-run of a run that renamed but did not record it: the
			// target is what this step leaves behind, so it is done.
			if err := m.recordRenamed(from); err != nil {
				return err
			}
			continue
		}
		if rootExists(data.Root(), to) {
			// A box's own release makes /data/downloads/<category> for every
			// Arr it runs, so a target of empty directories is the box's, not
			if err := removeEmptyTarget(data, to); err != nil {
				return err
			}
		}
		if err := data.Root().Rename(from, to); err != nil {
			return fmt.Errorf("rename %s to %s: %w", data.Path(from), data.Path(to), data.Err(from, err))
		}
		if err := m.recordRenamed(from); err != nil {
			return err
		}
		m.res.Renamed = append(m.res.Renamed, from+" to "+to)
	}
	return m.renameLibrary(data)
}

// renameLibrary is the second half of step 6: every directory the source kept an
// instance's library in becomes the category box's release uses, inside the
// library's own directory.
//
// They come after the two contract renames, so whichever name the source gave
// the library, the folders move in the one box gives it. A parent a rename
// emptied -- the source's 4K/ holding 4K/Movies and 4K/TV -- goes too, and only
// when it is empty.
func (m *migration) renameLibrary(data *safefs.Anchor) error {
	primary := m.p.PrimaryData()
	if primary == nil {
		return nil
	}
	var parents []string
	for _, pair := range primary.MediaRenames() {
		key := mediaKey(pair[0])
		if has(m.st.Renamed, key) {
			continue
		}
		from, to, ok := mediaRename(data.Root(), primary, pair)
		if !ok {
			if rootExists(data.Root(), to) {
				// A rename an earlier run made without recording it: the
				// target is what this step leaves behind.
				if err := m.recordRenamed(key); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("%s is not a directory, and the plan says %s becomes media/%s", data.Path(from), pair[0], pair[1])
		}
		if rootExists(data.Root(), to) {
			if err := removeEmptyTarget(data, to); err != nil {
				return err
			}
		}
		if err := data.Root().Rename(from, to); err != nil {
			return fmt.Errorf("rename %s to %s: %w", data.Path(from), data.Path(to), data.Err(from, err))
		}
		if err := m.recordRenamed(key); err != nil {
			return err
		}
		m.res.Renamed = append(m.res.Renamed, "media/"+pair[0]+" to media/"+pair[1])
		if parent := path.Dir(from); parent != path.Dir(to) {
			parents = append(parents, parent)
		}
	}
	// Deepest first, so 4K/Movies and 4K/TV leaving 4K empty removes it once.
	sort.Slice(parents, func(i, j int) bool { return len(parents[i]) > len(parents[j]) })
	for _, parent := range parents {
		empty, err := rootEmptyDir(data.Root(), parent)
		if err != nil || !empty {
			continue
		}
		_ = data.Root().Remove(parent)
	}
	return nil
}

// removeEmptyTarget removes a rename's target when it holds nothing but empty
// directories, which is what a box's own release leaves behind, and refuses one
// that holds a file.
func removeEmptyTarget(data *safefs.Anchor, to string) error {
	empty, err := rootEmptyTree(data.Root(), to)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", data.Path(to), data.Err(to, err))
	}
	if !empty {
		return fmt.Errorf("%s appeared while this migration ran and is not empty; what has to become a rename of another directory, so move that directory's contents elsewhere by hand", data.Path(to))
	}
	if err := rootRemoveEmptyTree(data.Root(), to); err != nil {
		return fmt.Errorf("remove the empty %s: %w", data.Path(to), data.Err(to, err))
	}
	return nil
}

// mediaKey is a library rename's name in the state record: the library
// directory's own path, so it can never collide with a contract directory's.
func mediaKey(from string) string { return plan.MediaDir + "/" + from }

// mediaRename is one library directory as apply moves it: the directory the
// source kept it in, and the one box's release uses, both named inside the data
// root a handler resolved.
func mediaRename(root *os.Root, d *plan.Data, pair [2]string) (from, to string, ok bool) {
	// The contract rename runs before the library's, so the library is under
	// media by then; a run before that rename still sees it under d.Media.
	base := ""
	for _, candidate := range []string{plan.MediaDir, d.Media} {
		if candidate == "" || candidate == base {
			continue
		}
		from, to = path.Join(candidate, pair[0]), path.Join(candidate, pair[1])
		if rootIsDir(root, from) || rootExists(root, to) {
			base = candidate
			break
		}
	}
	if base == "" {
		base = plan.MediaDir
		if !rootIsDir(root, base) && d.Media != "" {
			base = d.Media
		}
	}
	from = path.Join(base, pair[0])
	return from, path.Join(base, pair[1]), rootIsDir(root, from)
}

// recordRenamed writes one rename into the state before the next step starts.
func (m *migration) recordRenamed(name string) error {
	m.st.Renamed = append(m.st.Renamed, name)
	return saveState(m.root, m.name, m.st)
}

// move is step 7: each staged config becomes the instance's directory under the
// config root, both names inside the run's one handle on it.
func (m *migration) move() error {
	for _, name := range planApps(m.p) {
		if has(m.st.Moved, name) {
			continue
		}
		src, dst := m.stagingName(name), name
		if rootExists(m.root.Root(), dst) {
			empty, err := rootEmptyDir(m.root.Root(), dst)
			if err != nil {
				return fmt.Errorf("inspect %s: %w", m.root.Path(dst), m.root.Err(dst, err))
			}
			if !empty {
				return fmt.Errorf("%s appeared while this migration ran and is not empty; migrate moves %s there and will not replace it", m.root.Path(dst), name)
			}
			if err := m.root.Root().Remove(dst); err != nil {
				return fmt.Errorf("remove the empty %s: %w", m.root.Path(dst), m.root.Err(dst, err))
			}
		}
		if err := m.root.Root().Rename(src, dst); err != nil {
			return fmt.Errorf("move %s into %s: %w", m.staging(name), m.root.Path(dst), m.root.Err(src, err))
		}
		m.st.Moved = append(m.st.Moved, name)
		if err := saveState(m.root, m.name, m.st); err != nil {
			return err
		}
		m.res.Moved = append(m.res.Moved, name)
	}
	return nil
}

// adoptOwned is step 9: the adopted connections go into the release's ownership
// record, so wiring takes them over instead of creating a second one.
func (m *migration) adoptOwned(ctx context.Context) error {
	if m.st.Owned {
		return nil
	}
	if m.env.Owned == nil {
		for _, rep := range m.res.Reports {
			if len(rep.Owned) > 0 {
				return fmt.Errorf("%s: this run adopted connections and has no ownership record to put them in, and a release that cannot adopt them by id creates a second download client beside the one it migrated", rep.App)
			}
		}
		return nil
	}
	raw, err := m.env.Owned.Read(ctx)
	if err != nil {
		return fmt.Errorf("read owned.json: %w", err)
	}
	rec, seeded, err := seedOwned(raw, m.res.Reports, m.apps())
	if err != nil {
		return err
	}
	data, err := encodeOwned(rec)
	if err != nil {
		return err
	}
	before, err := wiring.ParseOwnedRecord(raw)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(before, rec) {
		if err := m.env.Owned.Write(ctx, data); err != nil {
			return fmt.Errorf("write owned.json: %w", err)
		}
	}
	m.res.Owned = seeded
	m.st.Owned = true
	return saveState(m.root, m.name, m.st)
}

// apps is the instance-to-catalog-app map the ownership seed needs.
func (m *migration) apps() map[string]string {
	out := make(map[string]string, len(m.p.Apps))
	for name := range m.p.Apps {
		out[name] = CatalogApp(name, m.env.Catalog)
	}
	return out
}

// enable is step 10: every instance the seedbox does not switch on yet is
// switched on, in the files, through the editor that splices rather than
// rewriting.
func (m *migration) enable() error {
	if m.env.Values == nil {
		return errors.New("no values editor: a migration switches the instances it moved on in the seedbox's files, and this run cannot")
	}
	for _, name := range planApps(m.p) {
		if m.alreadyEnabled(name) {
			continue
		}
		if err := m.env.Values.Enable(name, m.p.Apps[name]); err != nil {
			return fmt.Errorf("enable %s: %w", name, err)
		}
		m.res.Enabled = append(m.res.Enabled, name)
	}
	m.st.Values = true
	return saveState(m.root, m.name, m.st)
}

// cleanStaging removes the staged copies and the runner's files once every step
// is recorded. The record stays: it is what makes a re-run a no-op and what
// stops a second plan from starting over a migration that did not finish.
func (m *migration) cleanStaging() { cleanStaging(m.root, m.name) }

func cleanStaging(root *safefs.Anchor, name string) {
	f, err := root.Root().Open(name)
	if err != nil {
		return
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == stateFileName || e.Name() == journalFileName {
			continue
		}
		_ = root.Root().RemoveAll(path.Join(name, e.Name()))
	}
}

// has reports whether list holds name.
func has(list []string, name string) bool {
	for _, got := range list {
		if got == name {
			return true
		}
	}
	return false
}

// bytesText renders a byte count the way the summary says it.
func bytesText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d bytes", n)
	}
	v, exp := float64(n)/unit, 0
	for v >= unit && exp < 3 {
		v /= unit
		exp++
	}
	return fmt.Sprintf("%.1f %s", v, []string{"KiB", "MiB", "GiB", "TiB"}[exp])
}

// ownedID is an adopted connection's id, whichever kind it is.
func ownedID(o rewrite.Owned) string {
	if o.StringID != "" {
		return o.StringID
	}
	return fmt.Sprintf("%d", o.ID)
}
