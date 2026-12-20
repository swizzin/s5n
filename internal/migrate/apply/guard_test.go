package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreflightRefusesAHostPathHoldingCredentials(t *testing.T) {
	for _, tc := range []struct {
		name   string
		marker string
		where  string
	}{
		{"data root", ".ssh", "data"},
		{"config root", ".kube", "config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			p, raw := f.plan()
			target := f.dataRoot
			if tc.where == "config" {
				target = f.configRoot
			}
			if err := os.MkdirAll(filepath.Join(target, tc.marker), 0o700); err != nil {
				t.Fatal(err)
			}
			env := f.env(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{}))
			err := Preflight(p, raw, env)
			if err == nil {
				t.Fatalf("Preflight accepted a %s holding %s", tc.name, tc.marker)
			}
			for _, want := range []string{target, tc.marker, "repointing each app's paths to them", "swizzin reader does the move itself"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %v, want %q", err, want)
				}
			}
		})
	}
}
