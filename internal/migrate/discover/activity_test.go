package discover

import (
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

func TestUnstoppedActivityProof(t *testing.T) {
	p := &plan.Plan{Version: plan.Version, Apps: map[string]plan.App{
		"qbittorrent": {Kind: plan.Swizzin, Source: "qbittorrent"},
	}}
	tests := []struct {
		name    string
		inv     Inventory
		want    string
		wantErr []string
	}{
		{
			name: "stopped",
			inv:  Inventory{Host: HostFacts{Root: "/srv/root"}, Activity: Activity{State: ActivityStopped}},
			want: ActivityStopped,
		},
		{
			name: "running with stop recipe",
			inv: Inventory{
				Host: HostFacts{Root: "/srv/root"},
				Activity: Activity{State: ActivityRunning, Stop: StopRecipe{
					Commands: []string{"sudo systemctl stop nginx", "sudo systemctl stop qbittorrent@alice.service"},
					Notes:    []string{"stop nginx first: it holds ports 80 and 443"},
				}},
			},
			want: ActivityRunning,
		},
		{
			name: "unknown names why and root",
			inv: Inventory{
				Host:     HostFacts{Root: "/home/fixture"},
				Activity: Activity{State: ActivityUnknown, Why: "no unit state file at /var/lib/swizzin/unit-state"},
			},
			wantErr: []string{"cannot be proved", "no unit state file", "/home/fixture"},
		},
		{
			name:    "no activity state",
			inv:     Inventory{Host: HostFacts{Root: "/home/fixture"}},
			wantErr: []string{"cannot be proved", "no activity state", "/home/fixture"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := UnstoppedActivity(tc.inv, p)
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("UnstoppedActivity accepted %+v", tc.inv.Activity)
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %v, want %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("UnstoppedActivity: %v", err)
			}
			if got.State != tc.want {
				t.Errorf("state = %q, want %q", got.State, tc.want)
			}
			if tc.want == ActivityRunning && len(got.Stop.Commands) != 2 {
				t.Errorf("stop commands = %v, want both", got.Stop.Commands)
			}
		})
	}
	if _, err := UnstoppedActivity(Inventory{Activity: Activity{State: ActivityStopped}}, nil); err == nil || !strings.Contains(err.Error(), "no plan") {
		t.Fatalf("UnstoppedActivity(nil plan) = %v, want no-plan refusal", err)
	}
}
