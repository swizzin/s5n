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
