package hostapparmor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	wantProfile = "# box reloads containerd's default pod profile under this label\n" +
		"profile s5n-runtime flags=(unconfined) {\n}\n"
	priorProfile = "profile s5n-runtime flags=(unconfined) {\n}\n"
	wantDropIn   = "[Unit]\nAfter=apparmor.service\n\n[Service]\nAppArmorProfile=s5n-runtime\n"
)

// fakeRunner records each host command and optionally fails or runs a hook.
type fakeRunner struct {
	calls  []string
	fail   map[string]error
	onCall map[string]func()
}

func (r *fakeRunner) run(_ context.Context, name string, args ...string) error {
	key := strings.Join(append([]string{name}, args...), " ")
	r.calls = append(r.calls, key)
	if hook := r.onCall[key]; hook != nil {
		hook()
	}
	if err := r.fail[key]; err != nil {
		return err
	}
	return nil
}

// appArmorRoot builds a temp host with the sysfs, sysctl and parser files the
// probe reads.
func appArmorRoot(t *testing.T, enabled string, restricted *string) string {
	t.Helper()
	t.Setenv("container", "")
	root := t.TempDir()
	writeParser(t, root)
	if err := os.MkdirAll(filepath.Join(root, securityFS), 0o755); err != nil {
		t.Fatal(err)
	}
	if enabled != "" {
		p := filepath.Join(root, enabledFile)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(enabled), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if restricted != nil {
		p := filepath.Join(root, restrictedFile)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(*restricted), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func writeParser(t *testing.T, root string) {
	t.Helper()
	p := filepath.Join(root, parserFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func withoutParser(t *testing.T, root string) string {
	t.Helper()
	if err := os.Remove(filepath.Join(root, parserFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return root
}

func one() *string {
	s := "1\n"
	return &s
}

func zero() *string {
	s := "0\n"
	return &s
}

func TestEnabledRestrictedAndProbe(t *testing.T) {
	restrictedOnly := appArmorRoot(t, "", one())
	// A root with no securityfs directory at all.
	noSecurityFS := t.TempDir()
	if err := os.MkdirAll(filepath.Join(noSecurityFS, filepath.Dir(enabledFile)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noSecurityFS, enabledFile), []byte("Y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeParser(t, noSecurityFS)
	cases := []struct {
		name       string
		root       string
		enabled    bool
		restricted bool
		probe      State
	}{
		{"enabled and restricted", appArmorRoot(t, "Y\n", one()), true, true, State{Enabled: true, Restricted: true}},
		{"enabled, unrestricted", appArmorRoot(t, "Y\n", zero()), true, false, State{Enabled: true, Restricted: false}},
		{"enabled, sysctl missing", appArmorRoot(t, "Y\n", nil), true, false, State{Enabled: true, Restricted: false}},
		{"disabled", appArmorRoot(t, "N\n", one()), false, true, State{Enabled: false, Restricted: true}},
		{"bare Y is not enabled", appArmorRoot(t, "Y", one()), false, true, State{Enabled: false, Restricted: true}},
		{"missing enabled file", restrictedOnly, false, true, State{Enabled: false, Restricted: true}},
		{"missing securityfs", noSecurityFS, false, false, State{Enabled: false, Restricted: false}},
		{"missing parser", withoutParser(t, appArmorRoot(t, "Y\n", one())), false, true, State{Enabled: false, Restricted: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Enabled(tc.root); got != tc.enabled {
				t.Errorf("Enabled = %v, want %v", got, tc.enabled)
			}
			if got := Restricted(tc.root); got != tc.restricted {
				t.Errorf("Restricted = %v, want %v", got, tc.restricted)
			}
			if got := Probe(tc.root); got != tc.probe {
				t.Errorf("Probe = %+v, want %+v", got, tc.probe)
			}
		})
	}
}

func TestKernelEnabledIgnoresTheParser(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	if !KernelEnabled(root) {
		t.Fatal("KernelEnabled = false on an enabled kernel")
	}
	root = withoutParser(t, root)
	if !KernelEnabled(root) {
		t.Fatal("KernelEnabled = false without the parser")
	}
	if Enabled(root) {
		t.Fatal("Enabled = true without the parser")
	}
}

func TestEnabledMatchesContainerdContainerCheck(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	if !Enabled(root) {
		t.Fatal("Enabled = false with securityfs, parser and enabled Y")
	}
	t.Setenv("container", "1")
	if Enabled(root) {
		t.Fatal("Enabled = true inside a container, where containerd reports AppArmor unsupported")
	}
}

func TestLoadedReadsProfilesFile(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	profiles := filepath.Join(root, profilesFile)
	if err := os.MkdirAll(filepath.Dir(profiles), 0o755); err != nil {
		t.Fatal(err)
	}
	if Loaded(root) {
		t.Fatal("Loaded is true before the profiles file exists")
	}
	for _, tc := range []struct {
		content string
		want    bool
	}{
		{"/usr/bin/foo (enforce)\ns5n-runtime (unconfined)\n", true},
		{"cri-containerd.apparmor.d (enforce)\n", false},
		{"s5n-runtime-other (enforce)\n", false},
	} {
		if err := os.WriteFile(profiles, []byte(tc.content), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := Loaded(root); got != tc.want {
			t.Errorf("Loaded with %q = %v, want %v", tc.content, got, tc.want)
		}
	}
}

func TestDropInPresentChecksTheFile(t *testing.T) {
	root := t.TempDir()
	if DropInPresent(root) {
		t.Fatal("DropInPresent is true before the drop-in exists")
	}
	path := filepath.Join(root, dropInFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(wantDropIn), 0o644); err != nil {
		t.Fatal(err)
	}
	if !DropInPresent(root) {
		t.Fatal("DropInPresent is false with the drop-in on disk")
	}
}

func TestEnsureWritesLoadsAndDropsIn(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	profilePath := filepath.Join(root, profileFile)
	dropInPath := filepath.Join(root, dropInFile)
	r := &fakeRunner{onCall: map[string]func(){
		"apparmor_parser -Kr " + profilePath: func() {
			if err := os.MkdirAll(filepath.Join(root, filepath.Dir(profilesFile)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, profilesFile), []byte("s5n-runtime (unconfined)\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}}
	changed, err := Ensure(context.Background(), Options{Root: root, Run: r.run})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !changed {
		t.Fatal("Ensure reported no change on a restricted host")
	}
	gotProfile, err := os.ReadFile(profilePath)
	if err != nil {
		t.Fatalf("read profile: %v", err)
	}
	if string(gotProfile) != wantProfile {
		t.Errorf("profile = %q, want %q", gotProfile, wantProfile)
	}
	gotDropIn, err := os.ReadFile(dropInPath)
	if err != nil {
		t.Fatalf("read drop-in: %v", err)
	}
	if string(gotDropIn) != wantDropIn {
		t.Errorf("drop-in = %q, want %q", gotDropIn, wantDropIn)
	}
	if !DropInPresent(root) {
		t.Error("DropInPresent is false after Ensure")
	}
	if !Loaded(root) {
		t.Error("Loaded is false after Ensure loaded the profile")
	}
	wantCalls := []string{
		"apparmor_parser -Kr " + profilePath,
		"systemctl daemon-reload",
	}
	if strings.Join(r.calls, "|") != strings.Join(wantCalls, "|") {
		t.Errorf("calls = %q, want %q", r.calls, wantCalls)
	}
	for _, call := range r.calls {
		if strings.Contains(call, "restart") || strings.Contains(call, "k0s") {
			t.Errorf("Ensure restarted k0s: %q", call)
		}
	}
}

func TestEnsureSkipsAndRetiresStaleBridgeWithoutParser(t *testing.T) {
	root := withoutParser(t, appArmorRoot(t, "Y\n", one()))
	r := &fakeRunner{}
	changed, err := Ensure(context.Background(), Options{Root: root, Run: r.run})
	if err != nil {
		t.Fatalf("Ensure without a parser: %v", err)
	}
	if changed {
		t.Error("Ensure reported a change with no bridge on disk")
	}
	if len(r.calls) != 0 {
		t.Errorf("Ensure ran commands without a parser: %q", r.calls)
	}
	if DropInPresent(root) {
		t.Error("Ensure wrote a drop-in without a parser")
	}

	// A bridge from an earlier box must come off: its drop-in names a profile
	// apparmor.service cannot load, which stops k0s starting.
	for _, p := range []string{filepath.Join(root, profileFile), filepath.Join(root, dropInFile)} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("stale\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.calls = nil
	changed, err = Ensure(context.Background(), Options{Root: root, Run: r.run})
	if err != nil {
		t.Fatalf("Ensure retiring a stale bridge: %v", err)
	}
	if !changed {
		t.Error("Ensure did not report removing the stale bridge")
	}
	if DropInPresent(root) {
		t.Error("the stale drop-in is still on disk without a parser")
	}
	if _, err := os.Stat(filepath.Join(root, profileFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the stale profile is still on disk: %v", err)
	}
	for _, call := range r.calls {
		if strings.HasPrefix(call, "apparmor_parser") {
			t.Errorf("Ensure ran the parser without it: %q", call)
		}
	}

	t.Setenv("container", "1")
	for _, p := range []string{filepath.Join(root, profileFile), filepath.Join(root, dropInFile)} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("stale\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.calls = nil
	changed, err = Ensure(context.Background(), Options{Root: root, Run: r.run})
	if err != nil {
		t.Fatalf("Ensure retiring a stale bridge in a container environment: %v", err)
	}
	if !changed || DropInPresent(root) {
		t.Error("Ensure left or hid the stale drop-in without a parser in a container environment")
	}
}

func TestEnsureDoesNothingUnlessEnabledAndRestricted(t *testing.T) {
	cases := []struct {
		name string
		root string
	}{
		{"disabled", appArmorRoot(t, "N\n", one())},
		{"unrestricted", appArmorRoot(t, "Y\n", zero())},
		{"sysctl missing", appArmorRoot(t, "Y\n", nil)},
		{"enabled parameter missing", appArmorRoot(t, "", one())},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{fail: map[string]error{}}
			changed, err := Ensure(context.Background(), Options{Root: tc.root, Run: r.run})
			if err != nil {
				t.Fatalf("Ensure: %v", err)
			}
			if changed {
				t.Error("Ensure reported a change off a restricted host")
			}
			if len(r.calls) != 0 {
				t.Errorf("Ensure ran commands off a restricted host: %q", r.calls)
			}
			if _, err := os.Stat(filepath.Join(tc.root, profileFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("profile exists after a no-op: %v", err)
			}
			if _, err := os.Stat(filepath.Join(tc.root, dropInFile)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("drop-in exists after a no-op: %v", err)
			}
		})
	}
}

func TestEnsureIsIdempotent(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	profilePath := filepath.Join(root, profileFile)
	r := &fakeRunner{onCall: map[string]func(){
		"apparmor_parser -Kr " + profilePath: func() {
			if err := os.MkdirAll(filepath.Join(root, filepath.Dir(profilesFile)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, profilesFile), []byte("s5n-runtime (unconfined)\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}}
	if _, err := Ensure(context.Background(), Options{Root: root, Run: r.run}); err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	r.calls = nil
	changed, err := Ensure(context.Background(), Options{Root: root, Run: r.run})
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if changed {
		t.Error("second Ensure reported a change")
	}
	if len(r.calls) != 0 {
		t.Errorf("second Ensure ran commands: %q", r.calls)
	}
	// Files in place but the profile not loaded: Ensure loads it and reports the change.
	if err := os.Remove(filepath.Join(root, profilesFile)); err != nil {
		t.Fatal(err)
	}
	r.calls = nil
	changed, err = Ensure(context.Background(), Options{Root: root, Run: r.run})
	if err != nil {
		t.Fatalf("third Ensure: %v", err)
	}
	if !changed {
		t.Error("Ensure did not report loading an unloaded profile")
	}
	if len(r.calls) != 1 || !strings.HasPrefix(r.calls[0], "apparmor_parser -Kr ") {
		t.Errorf("calls = %q, want only the profile load", r.calls)
	}
}

func TestEnsureFailsWhenTheProfileCannotLoad(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	profilePath := filepath.Join(root, profileFile)
	r := &fakeRunner{fail: map[string]error{
		"apparmor_parser -Kr " + profilePath: errors.New("parser refused the profile"),
	}}
	if _, err := Ensure(context.Background(), Options{Root: root, Run: r.run}); err == nil {
		t.Fatal("Ensure succeeded although the profile did not load")
	}
	if DropInPresent(root) {
		t.Error("Ensure wrote the drop-in after a failed load")
	}
}

func TestReload(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	r := &fakeRunner{fail: map[string]error{}}
	if err := Reload(context.Background(), Options{Root: root, Run: r.run}); err != nil {
		t.Fatalf("Reload with no profile: %v", err)
	}
	if len(r.calls) != 0 {
		t.Errorf("Reload ran commands with no profile: %q", r.calls)
	}
	profilePath := filepath.Join(root, profileFile)
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(wantProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Reload(context.Background(), Options{Root: root, Run: r.run}); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	want := "apparmor_parser -r -K " + profilePath
	if len(r.calls) != 1 || r.calls[0] != want {
		t.Errorf("calls = %q, want [%q]", r.calls, want)
	}
	r.fail[want] = errors.New("busy")
	if err := Reload(context.Background(), Options{Root: root, Run: r.run}); err == nil {
		t.Fatal("Reload did not report the parser failure")
	}
}

func TestReloadSkipsAndRetiresStaleBridgeWithoutParser(t *testing.T) {
	root := withoutParser(t, appArmorRoot(t, "Y\n", one()))
	r := &fakeRunner{}
	if err := Reload(context.Background(), Options{Root: root, Run: r.run}); err != nil {
		t.Fatalf("Reload without a parser: %v", err)
	}
	if len(r.calls) != 0 {
		t.Errorf("Reload ran commands on a host with no bridge: %q", r.calls)
	}
	profilePath := filepath.Join(root, profileFile)
	dropInPath := filepath.Join(root, dropInFile)
	for _, p := range []string{profilePath, dropInPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("stale\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := Reload(context.Background(), Options{Root: root, Run: r.run}); err != nil {
		t.Fatalf("Reload retiring a stale bridge: %v", err)
	}
	if DropInPresent(root) {
		t.Error("Reload left a drop-in without a parser")
	}
	for _, call := range r.calls {
		if strings.HasPrefix(call, "apparmor_parser") {
			t.Errorf("Reload ran the parser without it: %q", call)
		}
	}
}

func TestRemoveWithoutParserRemovesTheBridgeWithoutUnloading(t *testing.T) {
	root := t.TempDir()
	profilePath := filepath.Join(root, profileFile)
	dropInPath := filepath.Join(root, dropInFile)
	for _, p := range []string{profilePath, dropInPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := &fakeRunner{}
	if err := Remove(context.Background(), Options{Root: root, Run: r.run}); err != nil {
		t.Fatalf("Remove without a parser: %v", err)
	}
	for _, p := range []string{profilePath, dropInPath} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still on disk: %v", p, err)
		}
	}
	for _, call := range r.calls {
		if strings.HasPrefix(call, "apparmor_parser") {
			t.Errorf("Remove ran the parser without it: %q", call)
		}
	}
	if len(r.calls) != 1 || r.calls[0] != "systemctl daemon-reload" {
		t.Errorf("calls = %q, want only daemon-reload after removing the drop-in", r.calls)
	}
}

func TestRemoveDeletesTheBridgeAndNeverFailsOnUnload(t *testing.T) {
	root := t.TempDir()
	writeParser(t, root)
	t.Setenv("container", "")
	profilePath := filepath.Join(root, profileFile)
	dropInPath := filepath.Join(root, dropInFile)
	for _, p := range []string{profilePath, dropInPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := &fakeRunner{fail: map[string]error{
		"apparmor_parser -R " + profilePath: errors.New("profile is busy"),
	}}
	if err := Remove(context.Background(), Options{Root: root, Run: r.run}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(dropInPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("drop-in still on disk: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(dropInPath)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty drop-in directory still on disk: %v", err)
	}
	if _, err := os.Stat(profilePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("profile still on disk: %v", err)
	}
	want := []string{
		"systemctl daemon-reload",
		"apparmor_parser -R " + profilePath,
	}
	if strings.Join(r.calls, "|") != strings.Join(want, "|") {
		t.Errorf("calls = %q, want %q", r.calls, want)
	}
}

func TestRemoveIsANoOpWhenNothingIsThere(t *testing.T) {
	root := t.TempDir()
	r := &fakeRunner{fail: map[string]error{}}
	if err := Remove(context.Background(), Options{Root: root, Run: r.run}); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if len(r.calls) != 0 {
		t.Errorf("Remove ran commands on a host with no bridge: %q", r.calls)
	}
}

func TestContainerdDefaultProfileNamesTheRuntimeAndKeepsContainerdRules(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"abi/3.0", "tunables/global", "abstractions/base"} {
		p := filepath.Join(root, appArmorDir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# test macro\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := containerdDefaultProfile(root, "")
	for _, want := range []string{
		"abi <abi/3.0>,\n",
		"#include <tunables/global>\n",
		"profile cri-containerd.apparmor.d flags=(attach_disconnected,mediate_deleted) {\n",
		"  #include <abstractions/base>\n",
		"  signal (receive) peer=unconfined,\n",
		"  signal (receive) peer=s5n-runtime,\n",
		"  signal (send,receive) peer=cri-containerd.apparmor.d,\n",
		"  signal (send,receive) peer=cri-containerd.apparmor.d//&unconfined,\n",
		"  deny mount,\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("profile missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "peer=/rootlesskit") {
		t.Errorf("profile has a rootlesskit rule without one:\n%s", got)
	}
	withRootless := containerdDefaultProfile(root, "/usr/bin/rootlesskit")
	if !strings.Contains(withRootless, "  signal (receive) peer=/usr/bin/rootlesskit,\n") {
		t.Errorf("profile missing the rootlesskit rule:\n%s", withRootless)
	}
	// Without /etc/apparmor.d macros, fall back to defining @{PROC} only.
	bare := containerdDefaultProfile(t.TempDir(), "")
	if !strings.HasPrefix(bare, "@{PROC}=/proc/\n\nprofile ") {
		t.Errorf("bare profile = %q", bare)
	}
}

func TestEnsureReloadsLoadedContainerdDefaultProfile(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	profilePath := filepath.Join(root, profileFile)
	profiles := filepath.Join(root, profilesFile)
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(priorProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profiles), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profiles, []byte("cri-containerd.apparmor.d (enforce)\ns5n-runtime (unconfined)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	var reloadedText string
	runInput := func(_ context.Context, input, name string, args ...string) error {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		reloadedText = input
		return nil
	}
	run := func(_ context.Context, name string, args ...string) error {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		return nil
	}
	changed, err := Ensure(context.Background(), Options{Root: root, Run: run, RunInput: runInput})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !changed {
		t.Error("Ensure reported no change when it wrote the drop-in")
	}
	if len(calls) != 3 || calls[0] != "apparmor_parser -Kr "+profilePath || calls[1] != "apparmor_parser -Kr" || calls[2] != "systemctl daemon-reload" {
		t.Errorf("calls = %q, want the runtime profile load, containerd reload then daemon-reload", calls)
	}
	if reloadedText == "" {
		t.Fatal("Ensure did not reload cri-containerd.apparmor.d")
	}
	if !strings.Contains(reloadedText, "signal (receive) peer=s5n-runtime,") {
		t.Errorf("reloaded profile does not allow signals from %s:\n%s", ProfileName, reloadedText)
	}
}

func TestEnsureFailsWhenContainerdDefaultProfileCannotReload(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	profilePath := filepath.Join(root, profileFile)
	profiles := filepath.Join(root, profilesFile)
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(priorProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profiles), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profiles, []byte("cri-containerd.apparmor.d (enforce)\ns5n-runtime (unconfined)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runInput := func(_ context.Context, input, name string, args ...string) error {
		if name == "apparmor_parser" && len(args) == 1 && args[0] == "-Kr" && strings.Contains(input, containerdProfileName) {
			return errors.New("parser refused replacement")
		}
		return nil
	}
	run := func(_ context.Context, name string, args ...string) error { return nil }
	if _, err := Ensure(context.Background(), Options{Root: root, Run: run, RunInput: runInput}); err == nil {
		t.Fatal("Ensure succeeded although the containerd default profile did not reload")
	}
	if DropInPresent(root) {
		t.Error("Ensure wrote the drop-in after a failed containerd profile reload")
	}
}

// An old bridge profile file triggers the one-time process-policy reload; once
// the revised profile is on disk, Ensure is a no-op with containerd loaded.
func TestEnsureReloadsContainerdProfileOnceAndIsIdempotent(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	profilePath := filepath.Join(root, profileFile)
	profiles := filepath.Join(root, profilesFile)
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(priorProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profiles), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profiles, []byte("cri-containerd.apparmor.d (enforce)\ns5n-runtime (unconfined)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	run := func(_ context.Context, name string, args ...string) error {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		return nil
	}
	runInput := func(_ context.Context, input, name string, args ...string) error {
		if !strings.Contains(input, "signal (receive) peer="+ProfileName+",") {
			t.Fatalf("reloaded profile does not carry the runtime peer: %q", input)
		}
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		return nil
	}
	opts := Options{Root: root, Run: run, RunInput: runInput}
	changed, err := Ensure(context.Background(), opts)
	if err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	if !changed {
		t.Error("first Ensure reported no change while replacing the profile text")
	}
	if len(calls) != 3 {
		t.Fatalf("first Ensure calls = %q, want profile load, containerd reload, daemon reload", calls)
	}
	calls = nil
	changed, err = Ensure(context.Background(), opts)
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if changed || len(calls) != 0 {
		t.Errorf("second Ensure = changed %v, calls %q; want an idempotent no-op", changed, calls)
	}
}

// A stdin-less test seam must fail instead of silently reloading an empty profile.
func TestEnsureRequiresRunInputWhenReloadingContainerdProfile(t *testing.T) {
	root := appArmorRoot(t, "Y\n", one())
	profilePath := filepath.Join(root, profileFile)
	profiles := filepath.Join(root, profilesFile)
	if err := os.MkdirAll(filepath.Dir(profilePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profilePath, []byte(priorProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(profiles), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profiles, []byte("cri-containerd.apparmor.d (enforce)\ns5n-runtime (unconfined)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(_ context.Context, name string, args ...string) error { return nil }
	if _, err := Ensure(context.Background(), Options{Root: root, Run: run}); err == nil || !strings.Contains(err.Error(), "RunInput") {
		t.Fatalf("Ensure with a stdin-less runner = %v, want a RunInput refusal", err)
	}
	if DropInPresent(root) {
		t.Error("Ensure wrote the drop-in after refusing the containerd profile reload")
	}
}
