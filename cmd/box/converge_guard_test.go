package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/attention"
	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/notice"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/say"
)

// fakeUpdateGuardReads is the cluster's half: two networks and two addresses the
// proof dials.
type fakeUpdateGuardReads struct {
	spec    hostguard.Spec
	outside string
	targets []string
	read    bool
}

func (f *fakeUpdateGuardReads) Networks(context.Context) (hostguard.Spec, error) {
	f.read = true
	return f.spec, nil
}

func (f *fakeUpdateGuardReads) Exemptions(context.Context) ([]hostguard.Exempt, error) {
	return []hostguard.Exempt{{Addr: "10.96.0.1", Port: 443}}, nil
}

func (f *fakeUpdateGuardReads) Outside(context.Context, hostguard.Spec) ([]string, error) {
	if f.outside == "" {
		return nil, nil
	}
	return []string{f.outside}, nil
}

func (f *fakeUpdateGuardReads) Targets(context.Context) ([]string, error) {
	return f.targets, nil
}

// fakeUpdateGuardHost records the write; its proof passes unless a test says
// otherwise.
type fakeUpdateGuardHost struct {
	written  *hostguard.Spec
	writeErr error
	proof    platform.Proof
	proved   int
}

func (f *fakeUpdateGuardHost) Write(_ context.Context, spec hostguard.Spec) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	f.written = &spec
	return nil
}

func (f *fakeUpdateGuardHost) Remove(context.Context) error { return nil }

func (f *fakeUpdateGuardHost) Prove(context.Context, []string) (platform.Proof, error) {
	f.proved++
	return f.proof, nil
}

// convergeGuardFixture is one update's guard run over a temp host: the record says
// what the cluster is, root's file may exist or not, and the units land in a
// directory instead of systemd.
type convergeGuardFixture struct {
	dir     string
	record  string
	unitDir string
	posted  []notice.Notice
	notices *healthRecord
	out     strings.Builder
	reads   *fakeUpdateGuardReads
	host    *fakeUpdateGuardHost
}

func newConvergeGuardFixture(t *testing.T, source bootstrap.Source) *convergeGuardFixture {
	t.Helper()
	f := &convergeGuardFixture{dir: t.TempDir(), notices: &healthRecord{}}
	// The guard's cannot-filter record is a host path: a test points it at its
	// own directory, never /var/lib/s5n.
	guardStateFile = filepath.Join(f.dir, "guard-state")
	t.Cleanup(func() { guardStateFile = "" })
	f.record = filepath.Join(f.dir, "cluster.yaml")
	f.unitDir = filepath.Join(f.dir, "units")
	rec := &bootstrap.Record{
		Source: source,
		// The guard reads through the run's own kubeconfig, never the record's
		// path, so this may name a file that is not there.
		Kubeconfig: "/etc/s5n/kubeconfig",
		Platform: bootstrap.PlatformConfig{
			GatewayAPI: bootstrap.ModeAuto, LoadBalancer: bootstrap.ModeAuto,
			Gateway: bootstrap.ModeAuto, CertManager: bootstrap.ModeAuto,
		},
	}
	if err := (bootstrap.FilesystemRecords{Path: f.record}).Save(rec); err != nil {
		t.Fatal(err)
	}
	f.reads = &fakeUpdateGuardReads{
		spec:    hostguard.Spec{V4: []string{"10.244.0.0/16", "10.96.0.0/12"}},
		targets: []string{"10.96.50.1:80", "10.244.0.7:10000"},
	}
	f.host = &fakeUpdateGuardHost{proof: platform.Proof{RootConnected: true}}
	return f
}

func (f *convergeGuardFixture) run(t *testing.T, conf hostconf.Config) {
	t.Helper()
	out := &say.Plain{W: &f.out, Err: &f.out}
	guardTurnOn{
		record:     f.record,
		unitDir:    f.unitDir,
		conf:       conf,
		release:    "0.6.2",
		out:        out,
		Options:    notice.Options{Box: "box.example.com", Seedbox: "seedbox"},
		Post:       func(n notice.Notice) { f.posted = append(f.posted, n) },
		Attention:  attention.Recorder{Writer: f.notices},
		Kubeconfig: filepath.Join(f.dir, "kubeconfig"),
		Reads:      func() (platform.GuardCluster, error) { return f.reads, nil },
		Host:       f.host,
	}.run(context.Background())
}

func (f *convergeGuardFixture) conf(t *testing.T) (hostconf.Config, bool) {
	t.Helper()
	cfg, exists, err := hostconf.Load(hostconf.Path(f.record))
	if err != nil {
		t.Fatal(err)
	}
	return cfg, exists
}

// An update on a host whose kernel cannot filter packets says the platform's one
// line once, then nothing: no warning and no notice on every wake. Root's answer
// is not written either.
func TestAnUpdateOnAHostThatCannotFilterPacketsIsQuietAfterTheFirstRun(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	f.host.writeErr = fmt.Errorf("%w: operation not supported", hostguard.ErrNoPacketFilter)
	f.run(t, hostconf.Defaults())
	if got := strings.Count(f.out.String(), "! "+hostguard.GuardOff); got != 1 {
		t.Fatalf("the first run said %q %d times, want once:\n%s", hostguard.GuardOff, got, f.out.String())
	}
	if len(f.posted) != 0 {
		t.Errorf("posted %d notices for a host that cannot filter, want none", len(f.posted))
	}
	f.out.Reset()
	f.run(t, hostconf.Defaults())
	if strings.Contains(f.out.String(), "! "+hostguard.GuardOff) {
		t.Errorf("the second run warned again:\n%s", f.out.String())
	}
	if _, err := os.Stat(hostconf.Path(f.record)); !os.IsNotExist(err) {
		t.Errorf("a host that cannot filter got root's answer written: %v", err)
	}
}

// A box box installed, with no answer in its file: the rule, the unit and the
// answer, and one notice saying the update did it.
func TestAnUpdateTurnsTheGuardOnWhereTheFileHasNoAnswer(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	f.run(t, hostconf.Defaults())
	if f.host.written == nil {
		t.Fatal("the guard was not written")
	}
	if got, want := strings.Join(f.host.written.V4, " "), "10.96.0.0/12 10.244.0.0/16"; got != want {
		t.Errorf("networks = %q, want %q", got, want)
	}
	cfg, exists := f.conf(t)
	if !exists {
		t.Fatal("the file is the record, and box wrote none")
	}
	if !cfg.GuardSet || !cfg.Guard {
		t.Fatalf("the answer reads back as %+v, want on", cfg)
	}
	raw, err := os.ReadFile(hostconf.Path(f.record))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "# box 0.6.2 turned this on") {
		t.Errorf("the comment does not name the release that turned it on:\n%s", raw)
	}
	if !strings.Contains(string(raw), "set host: off and run `sudo box bootstrap`") {
		t.Errorf("the comment does not say how to turn it off:\n%s", raw)
	}
	unit, err := os.ReadFile(filepath.Join(f.unitDir, hostconf.GuardFile))
	if err != nil {
		t.Fatalf("the boot unit is not installed: %v", err)
	}
	if !strings.Contains(string(unit), "host-guard load --record "+f.record) {
		t.Errorf("the unit does not load this record:\n%s", unit)
	}
	if f.host.proved != 1 {
		t.Errorf("the proof ran %d times, want once", f.host.proved)
	}
	if len(f.posted) != 1 {
		t.Fatalf("posted %d notices, want one", len(f.posted))
	}
	n := f.posted[0]
	if n.Event != notice.EventGuard || !strings.Contains(n.Text, "host guard on") {
		t.Errorf("notice = %+v, want the guard turned on", n)
	}
}

// The update that turns the guard on says so, and says how to turn it off, in the
// words root's file already carries: two rows, no more.
func TestAnUpdateSaysTheGuardIsOnAndHowToTurnItOff(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	f.run(t, hostconf.Defaults())
	out := f.out.String()
	if !strings.Contains(out, "✓ host guard") || !strings.Contains(out, "on · restricts host access to pod networking") {
		t.Errorf("the update does not say the guard was turned on:\n%s", out)
	}
	if !strings.Contains(out, "set guard.host: off in box.yaml, then") || !strings.Contains(out, "$ sudo box bootstrap") {
		t.Errorf("the update does not say how to turn it off:\n%s", out)
	}
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.Contains(line, "host guard") || strings.Contains(line, "turn it off") {
			lines++
		}
	}
	if lines != 2 {
		t.Errorf("the turn-on is %d lines, want two:\n%s", lines, out)
	}
}

// A check plans the guard the real run would turn on, from the two facts that
// decide it, and changes nothing.
func TestACheckPlansTheGuardTheRunWouldTurnOn(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	before, err := os.ReadFile(f.record)
	if err != nil {
		t.Fatal(err)
	}
	out := &say.Plain{W: &f.out}
	guardCheck(out, f.record, hostconf.Defaults())
	got := f.out.String()
	if !strings.Contains(got, "+ host guard") || !strings.Contains(got, "this update will turn it on") {
		t.Fatalf("the check does not plan the guard:\n%s", got)
	}
	after, err := os.ReadFile(f.record)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("the check wrote the cluster record")
	}
	if _, err := os.Stat(hostconf.Path(f.record)); !os.IsNotExist(err) {
		t.Errorf("the check wrote root's config: %v", err)
	}
	if _, err := os.Stat(hostguard.Path(f.record)); !os.IsNotExist(err) {
		t.Errorf("the check wrote the guard's inputs: %v", err)
	}
}

// A check says nothing about the guard where the run would do nothing: root has
// answered, or the cluster is not box's.
func TestACheckIsQuietWhereTheRunWouldNotTurnItOn(t *testing.T) {
	answered := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	foreign := newConvergeGuardFixture(t, bootstrap.SourceExternal)
	for _, tc := range []struct {
		name string
		f    *convergeGuardFixture
		conf hostconf.Config
	}{
		{"off is an answer", answered, hostconf.Config{GuardSet: true}},
		{"on is an answer", answered, hostconf.Config{Guard: true, GuardSet: true}},
		{"someone else's cluster", foreign, hostconf.Defaults()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.f.out.Reset()
			guardCheck(&say.Plain{W: &tc.f.out}, tc.f.record, tc.conf)
			if got := tc.f.out.String(); got != "" {
				t.Errorf("the check said %q, want nothing about the guard", got)
			}
		})
	}
}

// Root's answer, either way, is never changed by an update, and a cluster box did
// not install is never turned on by one.
func TestAnUpdateLeavesTheGuardAloneWhereItIsNotItsQuestion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source bootstrap.Source
		file   string
		conf   hostconf.Config
	}{
		{"off is an answer", bootstrap.SourceK0sManaged, "guard:\n  host: off\n", hostconf.Config{GuardSet: true}},
		{"on is an answer", bootstrap.SourceK0sManaged, "guard:\n  host: on\n", hostconf.Config{Guard: true, GuardSet: true}},
		{"someone else's cluster", bootstrap.SourceExternal, "", hostconf.Defaults()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConvergeGuardFixture(t, tc.source)
			path := hostconf.Path(f.record)
			if tc.file != "" {
				if err := os.WriteFile(path, []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f.run(t, tc.conf)
			if f.reads.read {
				t.Error("the cluster was read for a question this run does not ask")
			}
			if f.host.written != nil {
				t.Error("the guard was written")
			}
			after, err := os.ReadFile(path)
			if tc.file == "" {
				if !os.IsNotExist(err) {
					t.Errorf("box wrote the config file: %v", err)
				}
			} else if string(after) != tc.file {
				t.Errorf("root's answer changed:\n%s", after)
			}
			if _, err := os.Stat(filepath.Join(f.unitDir, hostconf.GuardFile)); !os.IsNotExist(err) {
				t.Errorf("a boot unit was installed: %v", err)
			}
			if len(f.posted) != 0 {
				t.Errorf("posted %d notices, want none", len(f.posted))
			}
		})
	}
}

// A rule that is on but not recorded is still the truth the run should tell: the
// warning names what is missing, and the next update writes the table again.
func TestAGuardThatCouldNotBeRecordedStillSaysItIsOn(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	// A directory where the file goes: readable as a path, not as a file.
	if err := os.Mkdir(hostconf.Path(f.record), 0o755); err != nil {
		t.Fatal(err)
	}
	f.run(t, hostconf.Defaults())
	if f.host.written == nil {
		t.Fatal("the guard was not written")
	}
	if !strings.Contains(f.out.String(), "could not record it") {
		t.Errorf("the run did not say the answer is missing:\n%s", f.out.String())
	}
	if len(f.posted) != 1 {
		t.Fatalf("posted %d notices, want one", len(f.posted))
	}
	if n := f.posted[0]; n.Event != notice.EventGuard || n.Error != "" {
		t.Errorf("notice = %+v, want the guard turned on", n)
	}
}

// A guard that cannot be written is one warning and one notice; no answer is
// written, so the next run asks itself again, and the update carries on.
func TestAFailedGuardWarnsAndWritesNoAnswer(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	f.host.writeErr = errors.New("operation not permitted")
	f.run(t, hostconf.Defaults())
	if _, exists := f.conf(t); exists {
		t.Error("a failed guard still wrote the answer")
	}
	if !strings.Contains(f.out.String(), "the host guard is not on") || !strings.Contains(f.out.String(), "operation not permitted") {
		t.Errorf("the run did not warn:\n%s", f.out.String())
	}
	if len(f.posted) != 1 {
		t.Fatalf("posted %d notices, want one", len(f.posted))
	}
	n := f.posted[0]
	if n.Event != notice.EventGuard || n.Error != "operation not permitted" {
		t.Errorf("notice = %+v, want the guard's failure and its reason", n)
	}
	if _, err := os.Stat(filepath.Join(f.unitDir, hostconf.GuardFile)); !os.IsNotExist(err) {
		t.Errorf("a failed guard installed a boot unit: %v", err)
	}
}

// A guard that comes on clears the condition an earlier run recorded.
func TestAnUpdateThatTurnsTheGuardOnClearsItsCondition(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	f.notices.open = []attention.Notice{{
		ID: "host-guard", Event: notice.EventGuard, Text: "host guard not on: operation not permitted",
		Since: time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC),
	}}
	f.run(t, hostconf.Defaults())
	if len(f.notices.open) != 0 {
		t.Fatalf("the guard is on and the record still holds %+v", f.notices.open)
	}
}

// A guard that is not on records the same sentence the webhook carries, without
// the box's name.
func TestAGuardThatIsNotOnRecordsTheSameCondition(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	f.host.writeErr = errors.New("operation not permitted")
	f.run(t, hostconf.Defaults())
	if len(f.notices.open) != 1 {
		t.Fatalf("the record holds %+v, want the guard's condition", f.notices.open)
	}
	got := f.notices.open[0]
	if got.ID != "host-guard" || got.Event != notice.EventGuard {
		t.Errorf("recorded %+v, want host-guard", got)
	}
	if len(f.posted) != 1 || got.Text != f.posted[0].Bare {
		t.Errorf("recorded %q, the webhook carried %q", got.Text, f.posted[0].Bare)
	}
}

// A host whose kernel cannot filter packets is status's off, not a person's
// problem: the record clears and nothing is told.
func TestAHostThatCannotFilterClearsTheConditionWithoutANotice(t *testing.T) {
	f := newConvergeGuardFixture(t, bootstrap.SourceK0sManaged)
	f.notices.open = []attention.Notice{{
		ID: "host-guard", Event: notice.EventGuard, Text: "host guard not on: operation not permitted",
		Since: time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC),
	}}
	f.host.writeErr = fmt.Errorf("%w: operation not supported", hostguard.ErrNoPacketFilter)
	f.run(t, hostconf.Defaults())
	if len(f.notices.open) != 0 {
		t.Fatalf("the record still holds %+v", f.notices.open)
	}
	if len(f.posted) != 0 {
		t.Errorf("posted %d notices for a host that cannot filter, want none", len(f.posted))
	}
}
