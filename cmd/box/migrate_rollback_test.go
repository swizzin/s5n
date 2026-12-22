package main

import (
	"bytes"
	"flag"
	"reflect"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/bundle"
	"github.com/swizzin/s5n/internal/say"
)

func TestMigrateApplyFlagSetHasRollback(t *testing.T) {
	fs := flag.NewFlagSet("migrate apply", flag.ContinueOnError)
	o := addMigrateApplyFlags(fs)
	if o.rollback == nil {
		t.Fatal("migrate apply has no --rollback flag")
	}
	if err := fs.Parse([]string{"--rollback", "snapshot.tar.gz"}); err != nil {
		t.Fatalf("parse --rollback: %v", err)
	}
	if !*o.rollback {
		t.Error("--rollback parsed false")
	}
	if got := fs.Arg(0); got != "snapshot.tar.gz" {
		t.Errorf("snapshot argument = %q", got)
	}
}

func TestOnlySwizzinsOwnServicesAreStartedOrDisabled(t *testing.T) {
	opened := &bundle.Opened{Source: map[string][]byte{
		"systemd/units": []byte("cron.service enabled\nnginx.service enabled\nqbittorrent@.service present\nqbittorrent@alice.service enabled\nsonarr.service enabled\nssh.service enabled\nsystemd-networkd.service enabled\n"),
		"unit-state":    []byte("nginx.service inactive\nqbittorrent@.service unknown\nqbittorrent@alice.service inactive\nrtorrent@alice.service inactive\nsonarr.service inactive\n"),
	}}
	got := rollbackUnits(opened)
	want := []string{"nginx.service", "qbittorrent@alice.service", "rtorrent@alice.service", "sonarr.service"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rollbackUnits = %v, want %v", got, want)
	}
}

func TestAFinishedSwizzinMigrationNamesTheServicesToDisable(t *testing.T) {
	var out bytes.Buffer
	reportSwizzinRestart(&say.Plain{W: &out}, []string{"nginx.service", "sonarr.service"})
	for _, want := range []string{"will start again at the next reboot", "$ sudo systemctl disable nginx.service sonarr.service"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	reportSwizzinRestart(&say.Plain{W: &out}, nil)
	if out.Len() != 0 {
		t.Errorf("a Kubernetes source printed swizzin's services:\n%s", out.String())
	}
}

func TestASwizzinServiceThatCameBackStopsTheMigration(t *testing.T) {
	old := unitIsActive
	unitIsActive = func(unit string) bool { return unit == "sonarr.service" }
	t.Cleanup(func() { unitIsActive = old })
	var out bytes.Buffer
	if err := refuseRunningSwizzin(&say.Plain{W: &out}, []string{"nginx.service", "sonarr.service"}); err == nil {
		t.Fatal("a running swizzin service was accepted")
	}
	if !strings.Contains(out.String(), "$ sudo systemctl stop sonarr.service") || strings.Contains(out.String(), "nginx") {
		t.Errorf("output:\n%s", out.String())
	}
	out.Reset()
	if err := refuseRunningSwizzin(&say.Plain{W: &out}, []string{"nginx.service"}); err != nil || out.Len() != 0 {
		t.Errorf("stopped services: %v\n%s", err, out.String())
	}
}

func TestGoingBackTurnsS5nOffBeforeSwizzinStarts(t *testing.T) {
	var out bytes.Buffer
	reportBackToSwizzin(&say.Plain{W: &out})
	flat := strings.Join(strings.Fields(strings.ReplaceAll(out.String(), "\\\n", " ")), " ")
	disable, reboot := strings.Index(flat, "systemctl disable k0scontroller.service box-update.timer box-host-guard.service"), strings.Index(flat, "$ sudo reboot")
	if disable < 0 || reboot < disable {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestAUnitThatIsStartingCountsAsRunning(t *testing.T) {
	for state, want := range map[string]bool{"active": true, "activating": true, "reloading": true, "inactive": false, "failed": false, "unknown": false, "": false} {
		if got := unitStateRuns(state); got != want {
			t.Errorf("unitStateRuns(%q) = %v", state, got)
		}
	}
}
