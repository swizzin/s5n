package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The detection is the tests kubelet and containerd apply: the securityfs
// directory, the parser at containerd's path, and a parameter whose first byte is
// Y, read from a root a test can build.
func TestAppArmorEnabledMatchesWhatKubeletAndContainerdCheck(t *testing.T) {
	t.Setenv("container", "")
	for _, tc := range []struct {
		name     string
		security bool   // /sys/kernel/security/apparmor exists
		enabled  string // contents of the enabled parameter; "" is not created
		parser   bool   // /sbin/apparmor_parser exists
		want     bool
	}{
		{name: "an AppArmor host", security: true, enabled: "Y\n", parser: true, want: true},
		{name: "AppArmor disabled in the kernel", security: true, enabled: "N\n", parser: true},
		{name: "no securityfs directory", enabled: "Y\n", parser: true},
		{name: "no enabled parameter", security: true, parser: true},
		{name: "a kernel that answers a bare Y", security: true, enabled: "Y", parser: true},
		{name: "a parameter that only ends in Y", security: true, enabled: "xY", parser: true},
		{name: "no apparmor_parser", security: true, enabled: "Y\n"},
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
			if tc.parser {
				if err := os.MkdirAll(filepath.Join(root, "sbin"), 0o755); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(root, "sbin/apparmor_parser"), "#!/bin/sh\n")
			}
			if got := AppArmorEnabled(root); got != tc.want {
				t.Fatalf("AppArmorEnabled = %v, want %v", got, tc.want)
			}
		})
	}
}

// Every configure records what this host enforces, so the chart's value follows the
// machine box runs on. A host whose kernel changes says so on the next run.
func TestConfigureRecordsTheHostsAppArmorAnswer(t *testing.T) {
	h := newHarness(t)
	h.decision.AppArmor = func() bool { return true }
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok"}
	if _, err := h.run(opts); err != nil {
		t.Fatalf("configure: %v\n%s", err, h.out)
	}
	if grant := h.read(h.grantPath); !strings.Contains(grant, "appArmor: true") {
		t.Fatalf("the grant does not record that this host enforces AppArmor:\n%s", grant)
	}

	h.decision.AppArmor = func() bool { return false }
	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("configure again: %v\n%s", err, h.out)
	}
	if !strings.Contains(strings.Join(res.GrantChanged, ","), "global.appArmor") {
		t.Fatalf("the re-run did not change the answer: %v", res.GrantChanged)
	}
	if grant := h.read(h.grantPath); !strings.Contains(grant, "appArmor: false") {
		t.Fatalf("the grant still records AppArmor on a host without it:\n%s", grant)
	}
}

// A host nobody told it about is "no": the chart's false leaves the pods as a plain
// install does, which kubelet on a host without AppArmor accepts.
func TestConfigureRecordsNoAppArmorWhenThereIsNoAnswer(t *testing.T) {
	h := newHarness(t)
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok"}
	if _, err := h.run(opts); err != nil {
		t.Fatalf("configure: %v\n%s", err, h.out)
	}
	if grant := h.read(h.grantPath); !strings.Contains(grant, "appArmor: false") {
		t.Fatalf("the grant records no answer for a host that has none:\n%s", grant)
	}
}
