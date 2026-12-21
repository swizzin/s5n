package swizzin

import (
	"context"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/discover"
)

func TestMixedUnknownAndDeactivatingUnitStatesRefuseStopped(t *testing.T) {
	t.Run("unrecorded unit beside inactive nginx", func(t *testing.T) {
		f := singleUserFixture(t)
		f.write("/var/lib/swizzin/unit-state", "nginx.service inactive\n")
		inv, err := NewWith(Options{Root: f.root, Mounts: fixtureMounts()}).Observe(context.Background())
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		if inv.Activity.State != discover.ActivityUnknown {
			t.Fatalf("Activity.State = %q, want unknown when an installed unit has no state", inv.Activity.State)
		}
		if !strings.Contains(inv.Activity.Why, "unit state") || !strings.Contains(inv.Activity.Why, "qbittorrent@alice.service") {
			t.Errorf("Activity.Why = %q, want the unrecorded unit named", inv.Activity.Why)
		}
	})
	t.Run("deactivating nginx still runs", func(t *testing.T) {
		f := singleUserFixture(t)
		f.write("/var/lib/swizzin/unit-state",
			"nginx.service deactivating\nqbittorrent@alice.service inactive\ntransmission@alice.service inactive\nsonarr.service inactive\n")
		inv, err := NewWith(Options{Root: f.root, Mounts: fixtureMounts()}).Observe(context.Background())
		if err != nil {
			t.Fatalf("Observe: %v", err)
		}
		if inv.Activity.State != discover.ActivityRunning {
			t.Fatalf("Activity.State = %q, want running while nginx is deactivating", inv.Activity.State)
		}
		if !strings.Contains(strings.Join(inv.Activity.Stop.Commands, " "), "nginx") {
			t.Errorf("stop commands = %v, want nginx", inv.Activity.Stop.Commands)
		}
	})
}
