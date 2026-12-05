package setup

import (
	"os"
	"path/filepath"
	"testing"
)

// The detection is kubelet's own test: the securityfs directory and a parameter
// whose first byte is Y, read from a root a test can build.
func TestAppArmorEnabledMatchesWhatKubeletChecks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		security bool   // /sys/kernel/security/apparmor exists
		enabled  string // contents of the enabled parameter; "" is not created
		want     bool
	}{
		{name: "an AppArmor host", security: true, enabled: "Y\n", want: true},
		{name: "AppArmor disabled in the kernel", security: true, enabled: "N\n"},
		{name: "no securityfs directory", enabled: "Y\n"},
		{name: "no enabled parameter", security: true},
		{name: "a kernel that answers a bare Y", security: true, enabled: "Y"},
		{name: "a parameter that only ends in Y", security: true, enabled: "xY"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.security {
				if err := os.MkdirAll(filepath.Join(root, appArmorSecurityFS), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tc.enabled != "" {
				if err := os.MkdirAll(filepath.Join(root, filepath.Dir(appArmorEnabled)), 0o755); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(root, appArmorEnabled), tc.enabled)
			}
			if got := AppArmorEnabled(root); got != tc.want {
				t.Fatalf("AppArmorEnabled = %v, want %v", got, tc.want)
			}
		})
	}
}
