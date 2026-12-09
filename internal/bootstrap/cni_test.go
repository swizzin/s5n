package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeCNIConfigs is a kubelet's network configuration directory as tests make it.
func writeCNIConfigs(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Another tool's network config in the kubelet's directory is named, and k0s's own is
// not: CNI takes the first file by name, and the first pods would join the other
// network, outside the podCIDR the host guard covers.
func TestAForeignNetworkConfigIsRefusedByName(t *testing.T) {
	dir := writeCNIConfigs(t, kubeRouterCNIConfig, "87-podman-bridge.conflist", "10-containerd-net.conf")
	got := cniRefusal(dir)
	for _, want := range []string{
		filepath.Join(dir, "10-containerd-net.conf") + ": another network config; move it aside, then run box bootstrap again",
		filepath.Join(dir, "87-podman-bridge.conflist") + ": another network config",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("refusal = %q, want it to contain %q", got, want)
		}
	}
	if strings.Contains(got, kubeRouterCNIConfig) {
		t.Errorf("refusal = %q, want k0s's own config left out", got)
	}
	// Names come in order, so two files read as two lines of one answer.
	if lines := strings.Split(got, "\n"); len(lines) != 2 || !strings.Contains(lines[0], "10-containerd-net.conf") {
		t.Errorf("refusal = %q, want two lines in name order", got)
	}
}

// k0s's own config, an empty directory and a directory that is not there are no
// conflict: box installs.
func TestOnlyKubeRoutersOwnNetworkConfigIsNoConflict(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  func(*testing.T) string
	}{
		{"k0s's own", func(t *testing.T) string { return writeCNIConfigs(t, kubeRouterCNIConfig) }},
		{"empty", func(t *testing.T) string { return t.TempDir() }},
		{"absent", func(t *testing.T) string { return filepath.Join(t.TempDir(), "net.d") }},
		{"a name that is not a config", func(t *testing.T) string { return writeCNIConfigs(t, "README", "10-kuberouter.conflist") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cniRefusal(tc.dir(t)); got != "" {
				t.Errorf("refusal = %q, want none", got)
			}
		})
	}
}

// A clean host with another network config is refused before k0s is fetched or
// installed, and the refusal names the file.
func TestACleanHostWithAnotherNetworkConfigInstallsNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		opts    Options
		preview bool
	}{
		{"install", Options{}, false},
		{"dry run", Options{DryRun: true}, false},
		{"preview", Options{Preview: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := &[]string{}
			src := &fakeSource{files: map[string][]byte{}, readErr: map[string]error{}, log: trace}
			inst := &fakeInstaller{log: trace}
			d := newDecision(src, nil, &fakeHost{}, &fakeRecords{log: trace}, inst)
			d.CNIDir = writeCNIConfigs(t, "87-podman-bridge.conflist")

			res, err := d.Bootstrap(context.Background(), tc.opts)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Action != ActionStop {
				t.Fatalf("action = %q, want stop; reason: %s", res.Action, res.Reason)
			}
			if !strings.Contains(res.Reason, "87-podman-bridge.conflist") || !strings.Contains(res.Reason, "move it aside") {
				t.Errorf("reason = %q, want the file and the one thing to do", res.Reason)
			}
			if len(inst.plans) != 0 {
				t.Errorf("installer plans = %v, want none", inst.plans)
			}
			if got := strings.Join(*trace, "|"); strings.Contains(got, "install k0s") || strings.Contains(got, "save record") {
				t.Errorf("the refusal reached a write: %v", *trace)
			}
		})
	}
}
