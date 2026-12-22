package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/migrate/plan"
)

// hermeticSourceEnv keeps auto-detection tests off the host's KUBECONFIG and
// cluster record.
func hermeticSourceEnv(t *testing.T) {
	t.Helper()
	t.Setenv("KUBECONFIG", "")
	old := sourceRecordPath
	sourceRecordPath = filepath.Join(t.TempDir(), "box.yaml")
	t.Cleanup(func() { sourceRecordPath = old })
}

func swizzinRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "install"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "install", ".qbittorrent.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

//nolint:gocognit // one table-driven test over the four detection combinations.
func TestDiscoverSourceAutoDetectsEachSourceCombination(t *testing.T) {
	const bothErr = "this host has a swizzin install and a Kubernetes cluster to read: pass --source swizzin or --source kubernetes"
	for _, tc := range []struct {
		name       string
		swizzin    bool
		cluster    bool
		kubeconfig bool
		wantKind   string
		wantErr    string
	}{
		{name: "swizzin only", swizzin: true, wantKind: plan.Swizzin},
		{name: "cluster only from-dir", cluster: true, wantKind: plan.Kubernetes},
		{name: "cluster only kubeconfig", cluster: true, kubeconfig: true, wantKind: plan.Kubernetes},
		{name: "both from-dir", swizzin: true, cluster: true, wantErr: bothErr},
		{name: "both kubeconfig", swizzin: true, cluster: true, kubeconfig: true, wantErr: bothErr},
		{name: "neither", wantErr: "no cluster recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hermeticSourceEnv(t)
			o := discoverOptions{Source: "auto"}
			if tc.swizzin {
				o.Root = swizzinRoot(t)
			} else {
				o.Root = t.TempDir()
			}
			if tc.cluster {
				if tc.kubeconfig {
					path := filepath.Join(t.TempDir(), "kubeconfig")
					if err := os.WriteFile(path, []byte(testKubeconfig), 0o600); err != nil {
						t.Fatal(err)
					}
					o.Kubeconfig = path
				} else {
					o.FromDir = t.TempDir()
				}
			}
			src, err := discoverSource(o)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("discoverSource = %v, want error containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("discoverSource: %v", err)
			}
			if src.Kind() != tc.wantKind {
				t.Fatalf("source Kind() = %q, want %q", src.Kind(), tc.wantKind)
			}
		})
	}
}

func TestDiscoverSourceSelectsSwizzin(t *testing.T) {
	hermeticSourceEnv(t)
	root := swizzinRoot(t)
	// Auto-detect swizzin evidence under --root when no Kubernetes source is named.
	src, err := discoverSource(discoverOptions{Root: root, Source: "auto"})
	if err != nil {
		t.Fatalf("discoverSource auto: %v", err)
	}
	if src.Kind() != plan.Swizzin {
		t.Fatalf("auto source Kind() = %q, want swizzin", src.Kind())
	}
	// Explicit --source swizzin works with --root and refuses Kubernetes-only flags.
	src, err = discoverSource(discoverOptions{Root: root, Source: "swizzin"})
	if err != nil || src.Kind() != plan.Swizzin {
		t.Fatalf("discoverSource swizzin = %v, %v", src, err)
	}
	if _, err := discoverSource(discoverOptions{Root: root, Source: "swizzin", FromDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "--from-dir") {
		t.Fatalf("--source swizzin with --from-dir = %v, want a refusal", err)
	}
	if _, err := discoverSource(discoverOptions{Root: root, Source: "nope"}); err == nil || !strings.Contains(err.Error(), "not a source") {
		t.Fatalf("--source nope = %v, want a refusal", err)
	}
	// With no swizzin evidence and saved manifests named, the existing Kubernetes
	// path wins.
	empty := t.TempDir()
	if err := os.MkdirAll(filepath.Join(empty, "install"), 0o755); err != nil {
		t.Fatal(err)
	}
	ksrc, err := discoverSource(discoverOptions{Root: empty, FromDir: t.TempDir(), Source: "auto"})
	if err != nil {
		t.Fatalf("discoverSource from-dir: %v", err)
	}
	if ksrc.Kind() != plan.Kubernetes {
		t.Fatalf("from-dir source Kind() = %q, want kubernetes", ksrc.Kind())
	}
	// Explicit --source picks the Kubernetes source even when swizzin is present.
	bothRoot := swizzinRoot(t)
	ksrc, err = discoverSource(discoverOptions{Root: bothRoot, FromDir: t.TempDir(), Source: "kubernetes"})
	if err != nil || ksrc.Kind() != plan.Kubernetes {
		t.Fatalf("--source kubernetes with swizzin present = %v, %v", ksrc, err)
	}
}

func TestDiscoverSourceDetectsKubeconfigEnv(t *testing.T) {
	hermeticSourceEnv(t)
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(testKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	src, err := discoverSource(discoverOptions{Root: t.TempDir(), Source: "auto"})
	if err != nil {
		t.Fatalf("discoverSource: %v", err)
	}
	if src.Kind() != plan.Kubernetes {
		t.Fatalf("source Kind() = %q, want kubernetes", src.Kind())
	}
}

func TestCutoverSwizzinRefusesSavedManifestsAndMultiSource(t *testing.T) {
	hermeticSourceEnv(t)
	root := swizzinRoot(t)
	// Swizzin is a host root reader: saved Kubernetes manifests are refused.
	o := cutoverOptions{discoverOptions: discoverOptions{Box: version, Root: root, Source: "swizzin", FromDir: t.TempDir(), Out: filepath.Join(t.TempDir(), "final.tar.gz")}}
	err := migrateCutover(context.Background(), o, quiet(t))
	if err == nil || !strings.Contains(err.Error(), "--from-dir") {
		t.Fatalf("cutover on swizzin with --from-dir = %v, want the --from-dir refusal", err)
	}
	// A host with both sources still refuses before reading either.
	o.Source = "auto"
	err = migrateCutover(context.Background(), o, quiet(t))
	if err == nil || !strings.Contains(err.Error(), "this host has a swizzin install and a Kubernetes cluster to read: pass --source swizzin or --source kubernetes") {
		t.Fatalf("auto cutover with both sources = %v, want the multi-source refusal", err)
	}
}

func TestBoxsOwnClusterIsNotASourceBesideSwizzin(t *testing.T) {
	hermeticSourceEnv(t)
	if err := (bootstrap.FilesystemRecords{Path: sourceRecordPath}).Save(&bootstrap.Record{Source: bootstrap.SourceK0sManaged, Kubeconfig: "/var/lib/k0s/pki/admin.conf",
		Platform: bootstrap.PlatformConfig{GatewayAPI: bootstrap.ModeExternal, LoadBalancer: bootstrap.ModeExternal, Gateway: bootstrap.ModeExternal, CertManager: bootstrap.ModeExternal}}); err != nil {
		t.Fatal(err)
	}
	if _, err := (bootstrap.FilesystemRecords{Path: sourceRecordPath}).Load(); err != nil {
		t.Fatal(err)
	}
	src, err := discoverSource(discoverOptions{Source: "auto", Root: swizzinRoot(t)})
	if err != nil || src.Kind() != plan.Swizzin {
		t.Fatalf("source %v, err %v; want swizzin without --source", src, err)
	}
	active, enabled := unitIsActive, unitIsEnabled
	t.Cleanup(func() { unitIsActive, unitIsEnabled = active, enabled })
	unitIsActive = func(string) bool { return true }
	for _, on := range []bool{true, false} {
		unitIsEnabled = func(string) bool { return on }
		if err := s5nTurnedOff(sourceRecordPath); (err == nil) != on {
			t.Errorf("k0s on %v: err = %v", on, err)
		} else if err != nil && !strings.Contains(portRangeHint(err).Error(), "turned off") {
			t.Errorf("the refusal reads %q", err)
		}
	}
}
