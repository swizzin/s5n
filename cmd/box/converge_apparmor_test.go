package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/release"
)

const (
	appArmorProfilePath = "etc/apparmor.d/s5n-runtime"
	appArmorDropInPath  = "etc/systemd/system/k0scontroller.service.d/10-s5n-apparmor.conf"
	appArmorPins        = "v1.37.4+k0s.0"
)

// appArmorHost is a temp root with the kernel's AppArmor files as named.
func appArmorHost(t *testing.T, enabled, restricted string) string {
	t.Helper()
	t.Setenv("container", "")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sys/kernel/security/apparmor"), 0o755); err != nil {
		t.Fatal(err)
	}
	parser := filepath.Join(root, "sbin/apparmor_parser")
	if err := os.MkdirAll(filepath.Dir(parser), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parser, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if enabled != "" {
		p := filepath.Join(root, "sys/module/apparmor/parameters/enabled")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(enabled), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if restricted != "" {
		p := filepath.Join(root, "proc/sys/kernel/apparmor_restrict_unprivileged_unconfined")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(restricted), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// appArmorHostWithoutParser is an enabled, restricted root with no parser.
func appArmorHostWithoutParser(t *testing.T) string {
	t.Helper()
	root := appArmorHost(t, "Y\n", "1\n")
	if err := os.Remove(filepath.Join(root, "sbin/apparmor_parser")); err != nil {
		t.Fatal(err)
	}
	return root
}

// appArmorHostRun fakes the commands the bridge runs and records their order.
type appArmorHostRun struct {
	root                 string
	trace                *[]string
	calls                []string
	fail                 map[string]error
	parserWritesProfiles bool
}

func (r *appArmorHostRun) run(_ context.Context, name string, args ...string) error {
	key := strings.Join(append([]string{name}, args...), " ")
	r.calls = append(r.calls, key)
	if r.trace != nil {
		*r.trace = append(*r.trace, "run "+key)
	}
	if r.parserWritesProfiles && name == "apparmor_parser" && len(args) > 0 && args[0] == "-Kr" {
		p := filepath.Join(r.root, "sys/kernel/security/apparmor/profiles")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte("s5n-runtime (unconfined)\n"), 0o644); err != nil {
			return err
		}
	}
	return r.fail[key]
}

func (r *appArmorHostRun) seedBridge(t *testing.T, root string) {
	t.Helper()
	for _, rel := range []string{appArmorProfilePath, appArmorDropInPath} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("seed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func profileExists(root string) bool {
	_, err := os.Stat(filepath.Join(root, appArmorProfilePath))
	return err == nil
}

func dropInExists(root string) bool {
	_, err := os.Stat(filepath.Join(root, appArmorDropInPath))
	return err == nil
}

func hasCall(calls []string, want string) bool {
	for _, call := range calls {
		if call == want {
			return true
		}
	}
	return false
}

// Ensure runs at the top of the hop, before k0s moves and before the platform
// and chart steps; the restart and its wait come after the hop and before the
// trim and platform.
func TestAHopConfinesTheRuntimeBeforeTheChart(t *testing.T) {
	c := newConvergeCase(t)
	root := appArmorHost(t, "Y\n", "1\n")
	var order []string
	r := &appArmorHostRun{root: root, trace: &order, parserWritesProfiles: true}
	pins := convergePins
	pins.K0s = appArmorPins
	conv := c.converge(pins)
	conv.appArmor = &hostAppArmorSeam{
		root: root, run: r.run,
		isRoot:     func() bool { return true },
		current:    func() string { return "unconfined (unconfined)" },
		advertised: func(context.Context) bool { return false },
		ready: func(context.Context) error {
			order = append(order, "ready")
			return nil
		},
		recreateWorkloads: func(context.Context) ([]string, error) {
			order = append(order, "workloads")
			return []string{"transmission"}, nil
		},
	}
	conv.hop = func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
		order = append(order, "hop")
		return bootstrap.K0sHopResult{}, nil
	}
	conv.trim = func(context.Context) (bootstrap.K0sTrimResult, error) {
		order = append(order, "trim")
		return bootstrap.K0sTrimResult{}, nil
	}
	conv.cluster = func(context.Context) (bootstrap.Result, error) {
		order = append(order, "cluster")
		return c.decision, nil
	}
	if err := conv.run(context.Background()); err != nil {
		t.Fatalf("converge: %v\n%s", err, c.out.String())
	}
	profile := filepath.Join(root, appArmorProfilePath)
	want := []string{
		"run apparmor_parser -Kr " + profile,
		"run systemctl daemon-reload",
		"hop",
		"run systemctl restart k0scontroller",
		"ready",
		"workloads",
		"trim",
		"cluster",
	}
	if strings.Join(order, "|") != strings.Join(want, "|") {
		t.Errorf("order = %q\nwant    %q", order, want)
	}
	if !profileExists(root) || !dropInExists(root) {
		t.Error("converge did not leave the profile and drop-in on disk")
	}
	if out := c.out.String(); !strings.Contains(out, "restarted under the s5n-runtime profile; recreated transmission") {
		t.Errorf("the restart has no confinement line:\n%s", out)
	}
}

// An external cluster's runtime is not box's to confine: no host files, no
// commands, no confinement line.
func TestAHopOnAnExternalClusterLeavesHostAppArmorAlone(t *testing.T) {
	c := newConvergeCase(t)
	root := appArmorHost(t, "Y\n", "1\n")
	r := &appArmorHostRun{root: root, parserWritesProfiles: true}
	rec := &bootstrap.Record{
		Source:     bootstrap.SourceExternal,
		Kubeconfig: "/etc/s5n/kubeconfig",
		Platform: bootstrap.PlatformConfig{
			GatewayAPI: bootstrap.ModeAuto, LoadBalancer: bootstrap.ModeAuto,
			Gateway: bootstrap.ModeAuto, CertManager: bootstrap.ModeAuto,
		},
		GatewayClass: "eg",
	}
	if err := (bootstrap.FilesystemRecords{Path: c.record}).Save(rec); err != nil {
		t.Fatal(err)
	}
	pins := convergePins
	pins.K0s = appArmorPins
	conv := c.converge(pins)
	conv.appArmor = &hostAppArmorSeam{
		root: root, run: r.run,
		isRoot:     func() bool { return true },
		current:    func() string { return "unconfined" },
		advertised: func(context.Context) bool { return false },
		ready: func(context.Context) error {
			t.Error("converge waited for a restart it must not do on an external cluster")
			return nil
		},
	}
	if err := conv.run(context.Background()); err != nil {
		t.Fatalf("converge: %v\n%s", err, c.out.String())
	}
	if len(r.calls) != 0 {
		t.Errorf("converge ran host commands on an external cluster: %q", r.calls)
	}
	if profileExists(root) || dropInExists(root) {
		t.Error("converge wrote the AppArmor bridge on an external cluster")
	}
	if out := c.out.String(); strings.Contains(out, "runtime confined") {
		t.Errorf("converge claimed the runtime was confined on an external cluster:\n%s", out)
	}
}

// A retiring k0s pin, or a binary advertising its management flag, removes the
// bridge and never installs or restarts it.
func TestAConvergeRetiresTheRuntimeBridge(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pin        string
		advertised bool
	}{
		{"k0s 1.38", "v1.38.0+k0s.0", false},
		{"capability flag", appArmorPins, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testConvergeRetiresTheRuntimeBridge(t, tc.pin, tc.advertised)
		})
	}
}

func testConvergeRetiresTheRuntimeBridge(t *testing.T, pin string, advertised bool) {
	t.Helper()
	c := newConvergeCase(t)
	root := appArmorHost(t, "Y\n", "1\n")
	r := &appArmorHostRun{root: root}
	r.seedBridge(t, root)
	pins := convergePins
	pins.K0s = pin
	conv := c.converge(pins)
	conv.appArmor = &hostAppArmorSeam{
		root: root, run: r.run,
		isRoot:     func() bool { return true },
		current:    func() string { return "unconfined" },
		advertised: func(context.Context) bool { return advertised },
		ready: func(context.Context) error {
			t.Error("converge waited after retiring the bridge")
			return nil
		},
	}
	if err := conv.run(context.Background()); err != nil {
		t.Fatalf("converge: %v\n%s", err, c.out.String())
	}
	if profileExists(root) || dropInExists(root) {
		t.Error("the retired bridge files are still on disk")
	}
	if _, err := os.Stat(filepath.Dir(filepath.Join(root, appArmorDropInPath))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the empty drop-in directory is still on disk: %v", err)
	}
	profile := filepath.Join(root, appArmorProfilePath)
	if !hasCall(r.calls, "systemctl daemon-reload") {
		t.Errorf("retirement did not daemon-reload: %q", r.calls)
	}
	if !hasCall(r.calls, "apparmor_parser -R "+profile) {
		t.Errorf("retirement did not try to unload the profile: %q", r.calls)
	}
	for _, call := range r.calls {
		if strings.Contains(call, "restart") || strings.Contains(call, "apparmor_parser -Kr") {
			t.Errorf("retirement ran %q", call)
		}
	}
	if out := c.out.String(); strings.Contains(out, "runtime confined") {
		t.Errorf("retirement claimed the runtime was confined:\n%s", out)
	}
	if c.decided != 1 {
		t.Errorf("the platform was decided %d times, want once", c.decided)
	}
}

// No restart is needed when the running k0s is already under s5n-runtime, or
// when the k0s hop itself restarted it under the drop-in.
func TestAConvergeRestartsOnlyWhenTheRuntimeIsNotConfined(t *testing.T) {
	t.Run("already confined", func(t *testing.T) {
		c := newConvergeCase(t)
		root := appArmorHost(t, "Y\n", "1\n")
		r := &appArmorHostRun{root: root, parserWritesProfiles: true}
		pins := convergePins
		pins.K0s = appArmorPins
		conv := c.converge(pins)
		conv.appArmor = &hostAppArmorSeam{
			root: root, run: r.run,
			isRoot:     func() bool { return true },
			current:    func() string { return "s5n-runtime (unconfined)" },
			advertised: func(context.Context) bool { return false },
			ready: func(context.Context) error {
				t.Error("converge waited for a restart it did not need")
				return nil
			},
			recreateWorkloads: func(context.Context) ([]string, error) {
				t.Error("converge recreated workloads that were already confined")
				return nil, nil
			},
		}
		if err := conv.run(context.Background()); err != nil {
			t.Fatalf("converge: %v\n%s", err, c.out.String())
		}
		if !profileExists(root) || !dropInExists(root) {
			t.Error("Ensure did not write the bridge on an already confined host")
		}
		if hasCall(r.calls, "systemctl restart k0scontroller") {
			t.Errorf("converge restarted k0s that was already confined: %q", r.calls)
		}
		if out := c.out.String(); strings.Contains(out, "runtime confined under") {
			t.Errorf("converge reported a restart it did not do:\n%s", out)
		}
	})

	t.Run("hop restarted k0s", func(t *testing.T) {
		c := newConvergeCase(t)
		root := appArmorHost(t, "Y\n", "1\n")
		var order []string
		r := &appArmorHostRun{root: root, trace: &order, parserWritesProfiles: true}
		pins := convergePins
		pins.K0s = appArmorPins
		conv := c.converge(pins)
		conv.appArmor = &hostAppArmorSeam{
			root: root, run: r.run,
			isRoot:     func() bool { return true },
			current:    func() string { return "unconfined" },
			advertised: func(context.Context) bool { return false },
			ready: func(context.Context) error {
				t.Error("converge waited for a restart the hop already did")
				return nil
			},
			recreateWorkloads: func(context.Context) ([]string, error) {
				order = append(order, "workloads")
				return []string{"transmission"}, nil
			},
		}
		conv.hop = func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
			order = append(order, "hop")
			return bootstrap.K0sHopResult{Changed: true, From: "v1.37.3+k0s.0", To: appArmorPins}, nil
		}
		conv.trim = func(context.Context) (bootstrap.K0sTrimResult, error) {
			order = append(order, "trim")
			return bootstrap.K0sTrimResult{}, nil
		}
		if err := conv.run(context.Background()); err != nil {
			t.Fatalf("converge: %v\n%s", err, c.out.String())
		}
		profile := filepath.Join(root, appArmorProfilePath)
		want := []string{
			"run apparmor_parser -Kr " + profile,
			"run systemctl daemon-reload",
			"hop",
			"workloads",
			"trim",
		}
		if strings.Join(order, "|") != strings.Join(want, "|") {
			t.Errorf("order = %q\nwant    %q", order, want)
		}
		if hasCall(r.calls, "systemctl restart k0scontroller") {
			t.Errorf("converge restarted k0s after the hop already did: %q", r.calls)
		}
		out := c.out.String()
		if !strings.Contains(out, "restarted under the s5n-runtime profile; recreated transmission") {
			t.Errorf("the hop's confinement row is missing:\n%s", out)
		}
		if !strings.Contains(out, "v1.37.3+k0s.0 → "+appArmorPins) {
			t.Errorf("the hop row is missing:\n%s", out)
		}
	})
}

// Enabled and restricted are both required: an AppArmor host whose kernel does
// not restrict unprivileged unconfined changes needs no bridge.
func TestTheRuntimeBridgeOnlyRunsOnAnEnabledRestrictedHost(t *testing.T) {
	for _, tc := range []struct {
		name       string
		enabled    string
		restricted string
		active     bool
	}{
		{"disabled", "N\n", "1\n", false},
		{"unrestricted", "Y\n", "0\n", false},
		{"sysctl missing", "Y\n", "", false},
		{"enabled and restricted", "Y\n", "1\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newConvergeCase(t)
			root := appArmorHost(t, tc.enabled, tc.restricted)
			var order []string
			r := &appArmorHostRun{root: root, trace: &order, parserWritesProfiles: true}
			pins := convergePins
			pins.K0s = appArmorPins
			conv := c.converge(pins)
			conv.appArmor = &hostAppArmorSeam{
				root: root, run: r.run,
				isRoot:     func() bool { return true },
				current:    func() string { return "unconfined" },
				advertised: func(context.Context) bool { return false },
				ready:      func(context.Context) error { return nil },
			}
			conv.hop = func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
				order = append(order, "hop")
				return bootstrap.K0sHopResult{}, nil
			}
			conv.trim = func(context.Context) (bootstrap.K0sTrimResult, error) {
				order = append(order, "trim")
				return bootstrap.K0sTrimResult{}, nil
			}
			if err := conv.run(context.Background()); err != nil {
				t.Fatalf("converge: %v\n%s", err, c.out.String())
			}
			profile := filepath.Join(root, appArmorProfilePath)
			gotProfile, gotDropIn := profileExists(root), dropInExists(root)
			if gotProfile != tc.active || gotDropIn != tc.active {
				t.Errorf("profile=%v drop-in=%v, want both %v", gotProfile, gotDropIn, tc.active)
			}
			hasRestart := hasCall(r.calls, "systemctl restart k0scontroller")
			if hasRestart != tc.active {
				t.Errorf("restart=%v, want %v; calls %q", hasRestart, tc.active, r.calls)
			}
			hasLoad := hasCall(r.calls, "apparmor_parser -Kr "+profile)
			if hasLoad != tc.active {
				t.Errorf("profile load=%v, want %v; calls %q", hasLoad, tc.active, r.calls)
			}
		})
	}
}

// A parser-less host skips confinement cleanly: no parser command, no restart and
// no stale drop-in left on k0scontroller.
func TestAHopWithoutParserSkipsConfinementAndRetiresTheBridge(t *testing.T) {
	c := newConvergeCase(t)
	root := appArmorHostWithoutParser(t)
	r := &appArmorHostRun{root: root}
	r.seedBridge(t, root)
	pins := convergePins
	pins.K0s = appArmorPins
	conv := c.converge(pins)
	conv.appArmor = &hostAppArmorSeam{
		root: root, run: r.run,
		isRoot:     func() bool { return true },
		current:    func() string { return "unconfined" },
		advertised: func(context.Context) bool { return false },
		ready: func(context.Context) error {
			t.Error("converge waited for a restart without a parser")
			return nil
		},
		recreateWorkloads: func(context.Context) ([]string, error) {
			t.Error("converge recreated workloads without a parser")
			return nil, nil
		},
	}
	conv.hop = func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
		return bootstrap.K0sHopResult{}, nil
	}
	conv.trim = func(context.Context) (bootstrap.K0sTrimResult, error) {
		return bootstrap.K0sTrimResult{}, nil
	}
	conv.cluster = func(context.Context) (bootstrap.Result, error) { return c.decision, nil }
	if err := conv.run(context.Background()); err != nil {
		t.Fatalf("converge: %v\n%s", err, c.out.String())
	}
	if profileExists(root) || dropInExists(root) {
		t.Error("the bridge is still on disk without a parser")
	}
	for _, call := range r.calls {
		if strings.HasPrefix(call, "apparmor_parser") || strings.Contains(call, "restart") {
			t.Errorf("converge ran %q without a parser", call)
		}
	}
	if out := c.out.String(); strings.Contains(out, "runtime confined") {
		t.Errorf("converge claimed the runtime was confined without a parser:\n%s", out)
	}
}

// A failed Ensure stops the hop before k0s moves and before the chart.
func TestAFailedAppArmorEnsureStopsTheHop(t *testing.T) {
	c := newConvergeCase(t)
	root := appArmorHost(t, "Y\n", "1\n")
	profile := filepath.Join(root, appArmorProfilePath)
	r := &appArmorHostRun{
		root: root, parserWritesProfiles: true,
		fail: map[string]error{"apparmor_parser -Kr " + profile: errors.New("permission denied")},
	}
	pins := convergePins
	pins.K0s = appArmorPins
	conv := c.converge(pins)
	hopCalled := false
	conv.appArmor = &hostAppArmorSeam{
		root: root, run: r.run,
		isRoot:     func() bool { return true },
		current:    func() string { return "unconfined" },
		advertised: func(context.Context) bool { return false },
	}
	conv.hop = func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
		hopCalled = true
		return bootstrap.K0sHopResult{}, nil
	}
	err := conv.run(context.Background())
	if err == nil {
		t.Fatal("converge carried on after the AppArmor profile failed to load")
	}
	for _, want := range []string{"AppArmor runtime profile", "permission denied"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to contain %q", err, want)
		}
	}
	if hopCalled {
		t.Error("the hop ran after Ensure failed")
	}
	if c.decided != 0 {
		t.Errorf("the platform was decided %d times after a failed Ensure", c.decided)
	}
}

// A failed restart or readiness wait fails the update clearly, before the trim
// and platform decision.
func TestAFailedRuntimeRestartOrWaitStopsTheHop(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*appArmorHostRun, string) *hostAppArmorSeam
		want  []string
	}{
		{
			name: "restart fails",
			setup: func(r *appArmorHostRun, root string) *hostAppArmorSeam {
				r.fail = map[string]error{"systemctl restart k0scontroller": errors.New("exit status 1")}
				return &hostAppArmorSeam{
					root: root, run: r.run,
					isRoot:     func() bool { return true },
					current:    func() string { return "unconfined" },
					advertised: func(context.Context) bool { return false },
					ready: func(context.Context) error {
						t.Error("converge waited after a failed restart")
						return nil
					},
				}
			},
			want: []string{"restarting k0s", "exit status 1"},
		},
		{
			name: "wait fails",
			setup: func(r *appArmorHostRun, root string) *hostAppArmorSeam {
				return &hostAppArmorSeam{
					root: root, run: r.run,
					isRoot:     func() bool { return true },
					current:    func() string { return "unconfined" },
					advertised: func(context.Context) bool { return false },
					ready:      func(context.Context) error { return errors.New("connection refused") },
				}
			},
			want: []string{"waiting for the k0s API", "connection refused"},
		},
		{
			name: "apps do not roll out",
			setup: func(r *appArmorHostRun, root string) *hostAppArmorSeam {
				return &hostAppArmorSeam{
					root: root, run: r.run,
					isRoot:     func() bool { return true },
					current:    func() string { return "unconfined" },
					advertised: func(context.Context) bool { return false },
					ready:      func(context.Context) error { return nil },
					recreateWorkloads: func(context.Context) ([]string, error) {
						return nil, errors.New("statefulset/transmission is not ready")
					},
				}
			},
			want: []string{"recreate the apps", "statefulset/transmission"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newConvergeCase(t)
			root := appArmorHost(t, "Y\n", "1\n")
			r := &appArmorHostRun{root: root, parserWritesProfiles: true}
			pins := convergePins
			pins.K0s = appArmorPins
			conv := c.converge(pins)
			conv.appArmor = tc.setup(r, root)
			conv.hop = func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
				return bootstrap.K0sHopResult{}, nil
			}
			conv.trim = func(context.Context) (bootstrap.K0sTrimResult, error) {
				t.Error("the trim ran after a failed AppArmor restart")
				return bootstrap.K0sTrimResult{}, nil
			}
			err := conv.run(context.Background())
			if err == nil {
				t.Fatal("converge carried on after a failed restart or wait")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %q, want it to contain %q", err, want)
				}
			}
			if c.decided != 0 {
				t.Errorf("the platform was decided %d times after a failed restart", c.decided)
			}
		})
	}
}

// The converge seam carries stdin for the containerd-profile reload; a parser
// refusal there stops the hop before k0s moves or the chart runs.
func TestAHopReloadsLoadedContainerdProfileThroughItsSeam(t *testing.T) {
	c := newConvergeCase(t)
	root := appArmorHost(t, "Y\n", "1\n")
	profile := filepath.Join(root, appArmorProfilePath)
	profiles := filepath.Join(root, "sys/kernel/security/apparmor/profiles")
	if err := os.MkdirAll(filepath.Dir(profile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, []byte("profile s5n-runtime flags=(unconfined) {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profiles), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profiles, []byte("cri-containerd.apparmor.d (enforce)\ns5n-runtime (unconfined)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &appArmorHostRun{root: root}
	reloaded := ""
	refuse := false
	seam := &hostAppArmorSeam{
		root: root,
		run:  r.run,
		runInput: func(_ context.Context, input, name string, args ...string) error {
			if refuse {
				return errors.New("parser refused the containerd profile")
			}
			reloaded = input
			return nil
		},
		isRoot:     func() bool { return true },
		current:    func() string { return "s5n-runtime (unconfined)" },
		advertised: func(context.Context) bool { return false },
	}
	pins := convergePins
	pins.K0s = appArmorPins
	conv := c.converge(pins)
	conv.appArmor = seam
	hopRan := false
	conv.hop = func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
		hopRan = true
		return bootstrap.K0sHopResult{}, nil
	}
	conv.trim = func(context.Context) (bootstrap.K0sTrimResult, error) { return bootstrap.K0sTrimResult{}, nil }
	conv.cluster = func(context.Context) (bootstrap.Result, error) { return c.decision, nil }
	if err := conv.run(context.Background()); err != nil {
		t.Fatalf("converge: %v", err)
	}
	if !strings.Contains(reloaded, "signal (receive) peer=s5n-runtime,") {
		t.Fatalf("containerd profile reload did not reach the seam with the runtime peer: %q", reloaded)
	}
	if !strings.Contains(string(mustRead(t, profile)), "# box reloads containerd's default pod profile under this label") {
		t.Fatal("the revised runtime profile was not written")
	}

	refuse = true
	hopRan = false
	if err := os.WriteFile(profile, []byte("profile s5n-runtime flags=(unconfined) {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := conv.run(context.Background()); err == nil || !strings.Contains(err.Error(), "reload cri-containerd.apparmor.d") {
		t.Fatalf("converge error = %v, want the containerd profile refusal", err)
	}
	if hopRan {
		t.Fatal("k0s moved after the containerd profile reload failed")
	}
}

// An already-armed box from the 0.8.33 release has the bridge on disk and
// s5n-runtime loaded, with containerd's default pod profile still carrying the
// old unconfined daemon peer. The next box update converges at a current k0s,
// so no hop or restart replaces that profile: Ensure must reload it in place
// and leave the already-confined runtime alone.
func TestAnAlreadyArmedBoxReloadsItsStaleContainerdProfileOnTheNextUpdate(t *testing.T) {
	c := newConvergeCase(t)
	root := appArmorHost(t, "Y\n", "1\n")
	profile := filepath.Join(root, appArmorProfilePath)
	dropIn := filepath.Join(root, appArmorDropInPath)
	profiles := filepath.Join(root, "sys/kernel/security/apparmor/profiles")
	for _, path := range []string{profile, dropIn, profiles} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(profile, []byte("profile s5n-runtime flags=(unconfined) {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropIn, []byte("[Unit]\nAfter=apparmor.service\n\n[Service]\nAppArmorProfile=s5n-runtime\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profiles, []byte("cri-containerd.apparmor.d (enforce)\ns5n-runtime (unconfined)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &appArmorHostRun{root: root}
	reloaded := ""
	seam := &hostAppArmorSeam{
		root: root,
		run:  r.run,
		runInput: func(_ context.Context, input, name string, args ...string) error {
			reloaded = input
			return nil
		},
		isRoot:     func() bool { return true },
		current:    func() string { return "s5n-runtime (unconfined)" },
		advertised: func(context.Context) bool { return false },
		ready: func(context.Context) error {
			t.Error("converge restarted and waited on an already-confined runtime")
			return nil
		},
		recreateWorkloads: func(context.Context) ([]string, error) {
			t.Error("converge recreated workloads on an already-confined runtime")
			return nil, nil
		},
	}
	pins := convergePins
	pins.K0s = appArmorPins
	conv := c.converge(pins)
	conv.appArmor = seam
	hopRan := false
	conv.hop = func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
		hopRan = true
		return bootstrap.K0sHopResult{}, nil
	}
	conv.trim = func(context.Context) (bootstrap.K0sTrimResult, error) { return bootstrap.K0sTrimResult{}, nil }
	if err := conv.run(context.Background()); err != nil {
		t.Fatalf("converge: %v\n%s", err, c.out.String())
	}
	if !hopRan {
		t.Fatal("the update did not reach its k0s check")
	}
	if !strings.Contains(reloaded, "signal (receive) peer=s5n-runtime,") {
		t.Fatalf("the stale containerd profile was not reloaded under s5n-runtime: %q", reloaded)
	}
	if !strings.Contains(string(mustRead(t, profile)), "# box reloads containerd's default pod profile under this label") {
		t.Fatal("the revised runtime profile was not written")
	}
	if got := string(mustRead(t, dropIn)); got != "[Unit]\nAfter=apparmor.service\n\n[Service]\nAppArmorProfile=s5n-runtime\n" {
		t.Fatalf("the active drop-in was rewritten: %q", got)
	}
	if hasCall(r.calls, "systemctl restart k0scontroller") || hasCall(r.calls, "systemctl daemon-reload") {
		t.Errorf("an already-armed box ran a restart or daemon-reload: %q", r.calls)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
