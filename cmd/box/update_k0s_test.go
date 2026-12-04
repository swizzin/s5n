package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/say"
)

// trimUpdateFixture is one update's k0s step over a temp host: the record says what
// the cluster is, and the trim is a fake so no command runs.
type trimUpdateFixture struct {
	dir    string
	record string
	out    strings.Builder
	// trimmed counts the calls the step made; result and err are what it answers.
	trimmed int
	result  bootstrap.K0sTrimResult
	err     error
	needed  bool
	needErr error
}

func newTrimUpdateFixture(t *testing.T, source bootstrap.Source) *trimUpdateFixture {
	t.Helper()
	f := &trimUpdateFixture{dir: t.TempDir()}
	f.record = filepath.Join(f.dir, "cluster.yaml")
	rec := &bootstrap.Record{
		Source: source,
		// The trim reads no kubeconfig; the record only says whose cluster this is.
		Kubeconfig: "/etc/s5n/kubeconfig",
		Platform: bootstrap.PlatformConfig{
			GatewayAPI: bootstrap.ModeAuto, LoadBalancer: bootstrap.ModeAuto,
			Gateway: bootstrap.ModeAuto, CertManager: bootstrap.ModeAuto,
		},
	}
	if err := (bootstrap.FilesystemRecords{Path: f.record}).Save(rec); err != nil {
		t.Fatal(err)
	}
	f.result = bootstrap.K0sTrimResult{Changed: true, Components: true}
	return f
}

func (f *trimUpdateFixture) run(t *testing.T) {
	t.Helper()
	out := &say.Plain{W: &f.out, Err: &f.out}
	trimOnUpdate{
		record: f.record,
		out:    out,
		Trim: func(context.Context) (bootstrap.K0sTrimResult, error) {
			f.trimmed++
			return f.result, f.err
		},
	}.run(context.Background())
}

func (f *trimUpdateFixture) check(t *testing.T) {
	t.Helper()
	trimCheck{
		record: f.record,
		out:    &say.Plain{W: &f.out},
		Needed: func() (bool, error) { return f.needed, f.needErr },
	}.run()
}

// A box box installed gets its k0s trimmed, and the update says what is off in one row.
func TestAnUpdateTrimsTheK0sBoxItInstalled(t *testing.T) {
	f := newTrimUpdateFixture(t, bootstrap.SourceK0sManaged)
	f.run(t)
	if f.trimmed != 1 {
		t.Fatalf("trimmed %d times, want once", f.trimmed)
	}
	out := f.out.String()
	if !strings.Contains(out, "✓ k0s") || !strings.Contains(out, "metrics-server, autopilot and update-prober off") {
		t.Errorf("the update does not say k0s was trimmed:\n%s", out)
	}
	if lines := strings.Count(strings.TrimSpace(out), "\n"); lines != 0 {
		t.Errorf("the trim is %d lines, want one:\n%s", lines+1, out)
	}
}

// A box already trimmed, and a box whose k0s is not box's, are both one silent step:
// the second is never even read.
func TestAnUpdateIsSilentWhereThereIsNothingToTrim(t *testing.T) {
	for _, tc := range []struct {
		name    string
		source  bootstrap.Source
		result  bootstrap.K0sTrimResult
		trimmed int
	}{
		{"already trimmed", bootstrap.SourceK0sManaged, bootstrap.K0sTrimResult{}, 1},
		{"someone else's cluster", bootstrap.SourceExternal, bootstrap.K0sTrimResult{Changed: true, Components: true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimUpdateFixture(t, tc.source)
			f.result = tc.result
			f.run(t)
			if f.trimmed != tc.trimmed {
				t.Errorf("trimmed %d times, want %d", f.trimmed, tc.trimmed)
			}
			if out := f.out.String(); out != "" {
				t.Errorf("the step said %q, want nothing", out)
			}
		})
	}
}

// A trim that could not finish is a warning with the one command that retries it: the
// update carries on, because the apps are unaffected.
func TestAFailedTrimWarnsAndNamesTheRetry(t *testing.T) {
	f := newTrimUpdateFixture(t, bootstrap.SourceK0sManaged)
	f.err = errors.New("systemctl restart k0scontroller: exit status 1")
	f.run(t)
	out := f.out.String()
	if !strings.Contains(out, "! k0s") || !strings.Contains(out, "unused components are still on") {
		t.Errorf("the update does not warn about k0s:\n%s", out)
	}
	if !strings.Contains(out, "systemctl restart k0scontroller: exit status 1") {
		t.Errorf("the warning does not name the failure:\n%s", out)
	}
	if !strings.Contains(out, "$ sudo box update") {
		t.Errorf("the warning does not name the command that retries it:\n%s", out)
	}
	if strings.Contains(out, "✓ k0s") {
		t.Errorf("a failed trim still reads as done:\n%s", out)
	}
}

// A run that only added the config keys says that, and does not claim the components
// moved; an edited config is one note naming the keys, never a change.
func TestAnUpdateSaysWhichHalfOfTheTrimItDid(t *testing.T) {
	configOnly := newTrimUpdateFixture(t, bootstrap.SourceK0sManaged)
	configOnly.result = bootstrap.K0sTrimResult{Changed: true, Config: true}
	configOnly.run(t)
	out := configOnly.out.String()
	if !strings.Contains(out, "✓ k0s") || !strings.Contains(out, "kube-router and kube-proxy metrics closed") {
		t.Errorf("the update does not say the config keys landed:\n%s", out)
	}
	if strings.Contains(out, "metrics-server, autopilot and update-prober off") {
		t.Errorf("the update says the components moved when only the config did:\n%s", out)
	}

	edited := newTrimUpdateFixture(t, bootstrap.SourceK0sManaged)
	edited.result = bootstrap.K0sTrimResult{ConfigEdit: "the config is not box's: set network.kuberouter.metricsPort and network.kubeProxy.metricsBindAddress"}
	edited.run(t)
	out = edited.out.String()
	if !strings.Contains(out, "! k0s") || !strings.Contains(out, "network.kuberouter.metricsPort") || !strings.Contains(out, "network.kubeProxy.metricsBindAddress") {
		t.Errorf("the update does not name the two keys it left:\n%s", out)
	}
	if strings.Contains(out, "✓ k0s") {
		t.Errorf("an edited config still reads as a trim:\n%s", out)
	}
}

// A check plans the trim the real run would do, from the record, the unit and the config
// alone.
func TestACheckPlansTheTrimTheRunWouldDo(t *testing.T) {
	f := newTrimUpdateFixture(t, bootstrap.SourceK0sManaged)
	f.needed = true
	f.check(t)
	out := f.out.String()
	if !strings.Contains(out, "+ k0s") || !strings.Contains(out, "this update would turn off metrics-server, autopilot and update-prober") ||
		!strings.Contains(out, "and close the kube-router and kube-proxy metrics") {
		t.Fatalf("the check does not plan the trim:\n%s", out)
	}
}

// A check is quiet where the run would do nothing, and where the unit cannot be read:
// only a real run warns.
func TestACheckIsQuietWhereThereIsNothingToTrim(t *testing.T) {
	for _, tc := range []struct {
		name    string
		source  bootstrap.Source
		needed  bool
		needErr error
	}{
		{"already trimmed", bootstrap.SourceK0sManaged, false, nil},
		{"someone else's cluster", bootstrap.SourceExternal, true, nil},
		{"the unit cannot be read", bootstrap.SourceK0sManaged, false, errors.New("no such file")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimUpdateFixture(t, tc.source)
			f.needed, f.needErr = tc.needed, tc.needErr
			f.check(t)
			if out := f.out.String(); out != "" {
				t.Errorf("the check said %q, want nothing", out)
			}
		})
	}
}
