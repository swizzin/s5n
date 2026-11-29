package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/hostguard/nft"
	"github.com/swizzin/s5n/internal/platform"
)

func guardTestSpec(t *testing.T) hostguard.Spec {
	t.Helper()
	spec, err := hostguard.Normalize(hostguard.Spec{V4: []string{"10.244.0.0/16"}})
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

// The e2e's switch must never reach the socket, nor leave the record behind: a
// plan-only run's host seam refuses before it writes anything.
func TestGuardPlanOnlyNeverReachesTheWriter(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "cluster.yaml")
	h := guardRun{record: record, planOnly: true}.host()
	if h == nil {
		t.Fatal("a plan-only run has no host seam at all")
	}
	if err := h.Write(context.Background(), guardTestSpec(t)); !errors.Is(err, nft.ErrPlanOnly) {
		t.Fatalf("Write = %v, want ErrPlanOnly", err)
	}
	if _, err := os.Stat(hostguard.Path(record)); !os.IsNotExist(err) {
		t.Errorf("plan-only wrote the guard record: %v", err)
	}
	if err := h.Remove(context.Background()); !errors.Is(err, nft.ErrPlanOnly) {
		t.Errorf("Remove = %v, want ErrPlanOnly", err)
	}
}

func TestGuardStateFollowsTheFileAndTheFlag(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "cluster.yaml")
	path := hostconf.Path(record)
	write := func(t *testing.T, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		file  string
		check func(*testing.T, platform.GuardState)
	}{
		{"absent asks", "update:\n  timer: on\n", func(t *testing.T, s platform.GuardState) {
			if !s.Ask || s.On || s.Off {
				t.Errorf("state = %+v, want a question", s)
			}
		}},
		{"on is on", "guard:\n  host: on\n", func(t *testing.T, s platform.GuardState) {
			if !s.On || s.Ask {
				t.Errorf("state = %+v, want on", s)
			}
		}},
		{"off is off", "guard:\n  host: off\n", func(t *testing.T, s platform.GuardState) {
			if !s.Off || s.Ask {
				t.Errorf("state = %+v, want off", s)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, tc.file)
			state := guardState(record, false, false, false)
			if state.TrustedError != "" {
				t.Skipf("this host's process table is not readable: %v", state.TrustedError)
			}
			tc.check(t, state)
		})
	}
	// --yes answers yes on a host with no answer, and keeps it.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	state := guardState(record, true, false, true)
	if state.TrustedError != "" {
		t.Skipf("this host's process table is not readable: %v", state.TrustedError)
	}
	if !state.On || state.Ask {
		t.Fatalf("state = %+v, want --yes to mean on", state)
	}
	if state.Save == nil {
		t.Fatal("no way to keep the answer")
	}
	if err := state.Save(true); err != nil {
		t.Fatal(err)
	}
	conf, _, err := hostconf.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !conf.GuardSet || !conf.Guard {
		t.Fatalf("the saved answer reads back as %+v", conf)
	}
}

// The proof's child answers "connected", "refused" or "could not test", and a
// refused connection is an answer, not an error.
func TestProbeGuardTellsRefusedFromConnected(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback listener: %v", err)
	}
	addr := ln.Addr().String()
	if code := probeGuard(addr, time.Second); code != 0 {
		t.Errorf("a listener answered %d, want 0", code)
	}
	ln.Close()
	if code := probeGuard(addr, time.Second); code != 3 {
		t.Errorf("a closed port answered %d, want refused (3)", code)
	}
	if code := probeGuard("", time.Second); code != 4 {
		t.Errorf("an empty address answered %d, want could-not-test (4)", code)
	}
}

// The e2e's switch is taken out of argv whatever spelling it arrives in, so a
// command that does not know it never sees it.
func TestTakeGuardPlanOnlyAcceptsEverySpelling(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
		rest []string
	}{
		{[]string{"--" + guardProberFlag, "--record", "r"}, true, []string{"--record", "r"}},
		{[]string{"-" + guardProberFlag, "x"}, true, []string{"x"}},
		{[]string{"--" + guardProberFlag + "=false"}, false, nil},
		{[]string{"--" + guardProberFlag + "=true"}, true, nil},
		{[]string{"--record", "r"}, false, []string{"--record", "r"}},
	} {
		got, rest, err := takeGuardPlanOnly(tc.args)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if got != tc.want {
			t.Errorf("%v = %v, want %v", tc.args, got, tc.want)
		}
		if len(rest) != len(tc.rest) {
			t.Errorf("%v left %v, want %v", tc.args, rest, tc.rest)
		}
	}
	if _, _, err := takeGuardPlanOnly([]string{"--" + guardProberFlag + "=maybe"}); err == nil {
		t.Error("a bad value was accepted")
	}
	if _, _, err := takeGuardPlanOnly([]string{"--" + guardProberFlag}); err != nil {
		t.Errorf("a bare switch was refused: %v", err)
	}
}
