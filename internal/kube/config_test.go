package kube

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/rest"
)

// writeKubeconfig puts a minimal, valid kubeconfig on disk. Nothing here
// contacts the server: building a client config is a file read.
func writeKubeconfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	data := `apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: test
  context:
    cluster: test
    user: test
users:
- name: test
  user:
    token: not-a-real-token
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// On the config, so a client built from it cannot be the one that forgot:
// client-go's deprecation notices otherwise go through klog into the run log.
func TestConfigInstallsTheWarningHandler(t *testing.T) {
	cfg, err := Config(writeKubeconfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WarningHandler == nil {
		t.Fatal("Config returned a config with no warning handler: client-go warnings would reach the run log")
	}
	if _, ok := cfg.WarningHandler.(rest.NoWarnings); !ok {
		t.Fatalf("warning handler = %T, want rest.NoWarnings", cfg.WarningHandler)
	}
	if cfg.Host != "https://127.0.0.1:6443" {
		t.Fatalf("host = %q, want the kubeconfig's server", cfg.Host)
	}
}

// The probe's half: bootstrap has the kubeconfig's bytes, not a path.
func TestConfigFromBytesInstallsTheWarningHandler(t *testing.T) {
	raw := []byte(`apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: test
  context: {cluster: test, user: test}
users:
- name: test
  user: {token: not-a-real-token}
`)
	cfg, err := ConfigFromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.WarningHandler.(rest.NoWarnings); !ok {
		t.Fatalf("warning handler = %T, want rest.NoWarnings", cfg.WarningHandler)
	}
}

// Helm inherits the policy because the getter wraps each config it builds.
func TestFlagsWrapHelmsConfigs(t *testing.T) {
	flags := Flags(writeKubeconfig(t), "s5n")
	cfg, err := flags.ToRESTConfig()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.WarningHandler.(rest.NoWarnings); !ok {
		t.Fatalf("Helm's config warning handler = %T, want rest.NoWarnings", cfg.WarningHandler)
	}
	ns, _, err := flags.ToRawKubeConfigLoader().Namespace()
	if err != nil {
		t.Fatal(err)
	}
	if ns != "s5n" {
		t.Fatalf("namespace = %q, want s5n", ns)
	}
}

// An empty path would let client-go fall back to KUBECONFIG or ~/.kube/config, a
// cluster box was never told to touch.
func TestConfigRefusesAnEmptyPath(t *testing.T) {
	if _, err := Config(""); err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
		t.Fatalf("err = %v, want a refusal for an empty path", err)
	}
}

// box is not a controller: it makes one install's burst of reads and then idles for
// minutes, so client-go's 5 QPS controller default is a wait with nothing behind it.
// The numbers are kubectl's discovery ones (k8s.io/kubectl v0.37.2, pkg/cmd/cmd.go:92).
func TestConfigSetsKubectlRateLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  func() (*rest.Config, error)
	}{
		{name: "a kubeconfig path", cfg: func() (*rest.Config, error) { return Config(writeKubeconfig(t)) }},
		{name: "Helm's getter", cfg: func() (*rest.Config, error) {
			return Flags(writeKubeconfig(t), "s5n").ToRESTConfig()
		}},
		{name: "Helm's getter with a request timeout", cfg: func() (*rest.Config, error) {
			return WithRequestTimeout(Flags(writeKubeconfig(t), "s5n"), time.Second).ToRESTConfig()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := tc.cfg()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.QPS != 50 || cfg.Burst != 300 {
				t.Fatalf("QPS/Burst = %v/%d, want 50/300: a preflight of 56 reviews would otherwise be throttled", cfg.QPS, cfg.Burst)
			}
		})
	}
}

// TestConfigExplicitPathMustExist keeps a typo an error rather than a fallback.
func TestConfigExplicitPathMustExist(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "gone")
	if _, err := Config(missing); err == nil {
		t.Fatal("a missing kubeconfig was accepted")
	}
}

// rest.Config.Timeout is the one bound client-go applies per request, which is
// what code making its own context needs: Helm's release storage reads with
// context.Background(). The warning policy survives it.
func TestWithRequestTimeoutBoundsEveryRequest(t *testing.T) {
	flags := WithRequestTimeout(Flags(writeKubeconfig(t), "testbox"), 3*time.Second)
	cfg, err := flags.ToRESTConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Timeout != 3*time.Second {
		t.Fatalf("timeout = %v, want 3s", cfg.Timeout)
	}
	if _, ok := cfg.WarningHandler.(rest.NoWarnings); !ok {
		t.Fatalf("warning handler = %T, want rest.NoWarnings: the timeout dropped it", cfg.WarningHandler)
	}
}
