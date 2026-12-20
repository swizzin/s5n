package main

// netproof_test.go pins when a cluster is proved to enforce NetworkPolicy: once
// per cluster box did not install, never on the k0s box it did, and never for a
// cluster a record already says was proved.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/netproof"
	"github.com/swizzin/s5n/internal/say"
)

// unheard is the reporter a test that does not read the screen hands the decision.
func unheard() *say.Plain { return &say.Plain{W: io.Discard} }

// fakeRecord is a record store in memory; a nil rec is no record at all.
type fakeRecord struct {
	rec     *bootstrap.Record
	loadErr error
	saveErr error
	saved   []*bootstrap.Record
}

func (f *fakeRecord) Load() (*bootstrap.Record, error) { return f.rec, f.loadErr }

func (f *fakeRecord) Save(rec *bootstrap.Record) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	f.saved = append(f.saved, rec)
	f.rec = rec
	return nil
}

func (f *fakeRecord) RecordPath() string { return "/etc/s5n/cluster.yaml" }

func externalRecord() *bootstrap.Record {
	return &bootstrap.Record{
		Source:       bootstrap.SourceExternal,
		Kubeconfig:   "/home/example/.kube/config",
		Distribution: bootstrap.DistKubeadm,
		Nodes:        1,
		Platform:     bootstrap.DefaultPlatform(),
	}
}

func managedRecord() *bootstrap.Record {
	rec := externalRecord()
	rec.Source = bootstrap.SourceK0sManaged
	return rec
}

// noProbe is what an older chart's image answers: nothing about the cluster was
// learned, so the run must not install behind an unproved policy.
func noProbe() error {
	return fmt.Errorf("%w: `s5n probe listen` printed its usage and exited 4", netproof.ErrNoProbe)
}

// TestAnOlderChartsImageIsRefused: the chart's image has no `probe listen`, so
// nothing was proved. A cluster box did not install may ignore NetworkPolicy, and
// the apps behind the login answer any pod that reaches them, so the run stops
// with one row naming the flag that takes the operator's word.
func TestAnOlderChartsImageIsRefused(t *testing.T) {
	rec := &fakeRecord{rec: externalRecord()}
	var screen bytes.Buffer
	ran := 0
	err := proveOnceNetworkPolicy(rec, &say.Plain{W: &screen}, false, "box apply", func() error {
		ran++
		return noProbe()
	})
	if err == nil {
		t.Fatal("an older chart's image installed on an unproved cluster")
	}
	if ran != 1 {
		t.Errorf("the proof ran %d times, want the one attempt", ran)
	}
	subject, ok := say.SubjectOf(err)
	if !ok {
		t.Fatalf("refusal = %v, want one ✗ row", err)
	}
	if subject.Name != "network policy: not proved" {
		t.Errorf("row name = %q, want the thing that was not proved", subject.Name)
	}
	joined := subject.Name + " " + strings.Join(subject.Facts, " ") + " " + subject.Why
	for _, want := range []string{"predates the network policy proof", "any pod", "NetworkPolicy"} {
		if !strings.Contains(joined, want) {
			t.Errorf("row = %q, want it to say %q", joined, want)
		}
	}
	if subject.Command != "box apply --trust-network-policy" {
		t.Errorf("row command = %q, want the flag that clears it", subject.Command)
	}
	if len(rec.saved) != 0 || rec.rec.NetworkPolicyProved {
		t.Errorf("saved %+v, want nothing: no cluster was proved", rec.saved)
	}
	if strings.Contains(screen.String(), "✓") {
		t.Errorf("transcript = %q, want no pass row for a proof that did not run", screen.String())
	}
}

// TestTrustingAnOlderChartInstallsAndProvesNothing: --trust-network-policy is the
// operator's word, so the run goes on with one ! row, and nothing is recorded: a
// record saying proved would be a proof box never made.
func TestTrustingAnOlderChartInstallsAndProvesNothing(t *testing.T) {
	rec := &fakeRecord{rec: externalRecord()}
	var screen bytes.Buffer
	ran := 0
	err := proveOnceNetworkPolicy(rec, &say.Plain{W: &screen}, true, "box apply", func() error {
		ran++
		return noProbe()
	})
	if err != nil {
		t.Fatalf("proveOnceNetworkPolicy with the override: %v", err)
	}
	if ran != 1 {
		t.Errorf("the proof ran %d times, want the one attempt", ran)
	}
	if len(rec.saved) != 0 || rec.rec.NetworkPolicyProved {
		t.Errorf("saved %+v, want nothing: a trusted run proved nothing", rec.saved)
	}
	if !strings.HasPrefix(screen.String(), "! ") {
		t.Errorf("transcript = %q, want one ! row", screen.String())
	}
	if !strings.Contains(screen.String(), "predates the network policy proof") ||
		!strings.Contains(screen.String(), "--trust-network-policy") {
		t.Errorf("transcript = %q, want it to say what was not proved and what was trusted", screen.String())
	}
}

// TestTheProofRunsOnAClusterBoxDidNotInstall: an external cluster is proved, and
// the record keeps the answer so the next apply does not prove it again.
func TestTheProofRunsOnAClusterBoxDidNotInstall(t *testing.T) {
	rec := &fakeRecord{rec: externalRecord()}
	ran := 0
	if err := proveOnceNetworkPolicy(rec, unheard(), false, "box apply", func() error { ran++; return nil }); err != nil {
		t.Fatalf("proveOnceNetworkPolicy: %v", err)
	}
	if ran != 1 {
		t.Fatalf("the proof ran %d times, want 1", ran)
	}
	if len(rec.saved) != 1 || !rec.saved[0].NetworkPolicyProved {
		t.Fatalf("saved %+v, want the record with the proof", rec.saved)
	}
	if !rec.rec.NetworkPolicyProved {
		t.Error("the stored record does not carry the proof")
	}

	// The next apply reads the record and proves nothing.
	if err := proveOnceNetworkPolicy(rec, unheard(), false, "box apply", func() error { ran++; return nil }); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if ran != 1 {
		t.Errorf("a recorded proof was proved again (%d runs)", ran)
	}
}

// TestTheProofSkipsTheK0sClusterBoxInstalled: k0s installs kube-router, and the
// record says which cluster this is.
func TestTheProofSkipsTheK0sClusterBoxInstalled(t *testing.T) {
	rec := &fakeRecord{rec: managedRecord()}
	ran := false
	if err := proveOnceNetworkPolicy(rec, unheard(), false, "box apply", func() error { ran = true; return nil }); err != nil {
		t.Fatalf("proveOnceNetworkPolicy: %v", err)
	}
	if ran {
		t.Error("the k0s cluster box installed was proved")
	}
	if len(rec.saved) != 0 {
		t.Errorf("saved %+v, want nothing written", rec.saved)
	}
}

// TestTheProofRunsWithNoRecordAndWritesNone: apply on a cluster bootstrap never
// decided on proves it and records nothing, because apply does not choose a
// cluster.
func TestTheProofRunsWithNoRecordAndWritesNone(t *testing.T) {
	rec := &fakeRecord{}
	ran := false
	if err := proveOnceNetworkPolicy(rec, unheard(), false, "box apply", func() error { ran = true; return nil }); err != nil {
		t.Fatalf("proveOnceNetworkPolicy: %v", err)
	}
	if !ran {
		t.Error("a cluster with no record was not proved")
	}
	if len(rec.saved) != 0 {
		t.Errorf("saved %+v, want no record written", rec.saved)
	}
}

// TestAFailedProofWritesNoRecord: the proof's refusal stands alone; a cluster that
// ignored policy must not be recorded as one that enforced it.
func TestAFailedProofWritesNoRecord(t *testing.T) {
	rec := &fakeRecord{rec: externalRecord()}
	err := proveOnceNetworkPolicy(rec, unheard(), false, "box apply", func() error { return errors.New("does not enforce NetworkPolicy") })
	if err == nil || err.Error() != "does not enforce NetworkPolicy" {
		t.Fatalf("err = %v, want the proof's own", err)
	}
	if len(rec.saved) != 0 {
		t.Errorf("saved %+v after a refused proof", rec.saved)
	}
}

// TestTheProofStopsOnARecordItCannotRead: a record box cannot read stops the run
// rather than proving a cluster it cannot identify.
func TestTheProofStopsOnARecordItCannotRead(t *testing.T) {
	rec := &fakeRecord{loadErr: errors.New("cluster.yaml: unknown key \"bogus\"")}
	ran := false
	err := proveOnceNetworkPolicy(rec, unheard(), false, "box apply", func() error { ran = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Fatalf("err = %v, want the read failure", err)
	}
	if ran {
		t.Error("proved a cluster whose record could not be read")
	}
}

// TestAFailedSaveIsAnError: the answer must be kept or the run says why not, or
// every apply proves the same cluster again in silence.
func TestAFailedSaveIsAnError(t *testing.T) {
	rec := &fakeRecord{rec: externalRecord(), saveErr: errors.New("read-only file system")}
	if err := proveOnceNetworkPolicy(rec, unheard(), false, "box apply", func() error { return nil }); err == nil {
		t.Fatal("proveOnceNetworkPolicy swallowed a failed save")
	}
}
