package main

import (
	"testing"

	"github.com/swizzin/s5n/internal/update"
)

func TestStatusNamesAPinWhoseUpdateFailed(t *testing.T) {
	facts := statusFacts{State: update.State{PinsFailed: []update.PinFailure{{Held: map[string]string{"sonarr": "sha256:b"}, With: []string{"lidarr"}}, {Held: map[string]string{"radarr": "sha256:a"}}}}}
	if got, want := statusHeld(facts), "held: radarr (update failed), sonarr (update failed)"; got != want {
		t.Errorf("statusHeld = %q, want %q", got, want)
	}
}

func TestStatusHoldsOnlyReleasesThisBoxWouldTake(t *testing.T) {
	facts := statusFacts{BoxVersion: "0.6.0", Installed: "0.5.0"}
	facts.State.Failed = []string{"0.6.0-rc.1", "0.6.0"}
	if got, want := statusHeld(facts), "held: release 0.6.0 (failed)"; got != want {
		t.Errorf("statusHeld = %q, want %q", got, want)
	}
	facts.BoxVersion = "0.6.0-rc.2"
	if got, want := statusHeld(facts), "held: release 0.6.0-rc.1 (failed), release 0.6.0 (failed)"; got != want {
		t.Errorf("on a candidate box statusHeld = %q, want %q", got, want)
	}
}
