package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostapparmor"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/setup"
)

const (
	testExternalAppArmorWarning = "AppArmor: box doesn't manage this cluster's runtime, so a host profile such as Transmission's can deny an app its config. Confine the cluster's containerd and runc, or run s5n on a k0s that box installs."
	testStaleAppArmorWarning    = "AppArmor: the s5n-runtime profile isn't in place. Run `sudo box update` to install it; update restarts k0s and recreates the apps."
	testConfiguredAppArmorWarn  = "AppArmor: installed the s5n-runtime profile. k0s keeps its old profile until it restarts. Run `sudo box update` to restart it and recreate the apps."
	testGrantAppArmorWarning    = "AppArmor: this host cannot load the profile the grant names, so the pods will fail. Run `sudo box update` to turn AppArmor off and recreate the apps."
)

// containerdLoaded is the kernel's list once containerd has found AppArmor supported.
const containerdLoaded = "cri-containerd.apparmor.d (enforce)\n"

func writeAppArmorFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// appArmorTestRoot builds the host state the hostapparmor reads see: enabled,
// restricted and with the parser, with the loaded profile and drop-in when asked.
func appArmorTestRoot(t *testing.T, enabled, restricted bool) string {
	t.Helper()
	t.Setenv("container", "")
	root := t.TempDir()
	if enabled {
		writeAppArmorFile(t, filepath.Join(root, "sys/kernel/security/apparmor/profiles"), containerdLoaded)
		writeAppArmorFile(t, filepath.Join(root, "sys/module/apparmor/parameters/enabled"), "Y\n")
		writeAppArmorFile(t, filepath.Join(root, "sbin/apparmor_parser"), "#!/bin/sh\n")
	}
	if restricted {
		writeAppArmorFile(t, filepath.Join(root, "proc/sys/kernel/apparmor_restrict_unprivileged_unconfined"), "1\n")
	}
	return root
}

// appArmorParserlessHost is an AppArmor-enabled, restricted host without the
// parser, the reporter's Debian 13 image.
func appArmorParserlessHost(t *testing.T) string {
	t.Helper()
	root := appArmorTestRoot(t, true, true)
	if err := os.Remove(filepath.Join(root, "sbin/apparmor_parser")); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeAppArmorLoaded(t *testing.T, root string, loaded bool) {
	t.Helper()
	body := containerdLoaded
	if loaded {
		body += "s5n-runtime (enforce)\n"
	}
	writeAppArmorFile(t, filepath.Join(root, "sys/kernel/security/apparmor/profiles"), body)
}

func writeAppArmorDropIn(t *testing.T, root string, present bool) {
	t.Helper()
	path := filepath.Join(root, "etc/systemd/system/k0scontroller.service.d/10-s5n-apparmor.conf")
	if !present {
		return
	}
	writeAppArmorFile(t, path, "[Service]\nAppArmorProfile=s5n-runtime\n")
}

func appArmorRecordPath(t *testing.T, source bootstrap.Source) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cluster.yaml")
	if source == "" {
		return path
	}
	body := fmt.Sprintf(`source: %s
kubeconfig: /tmp/kubeconfig
distribution: k3s
nodes: 1
platform:
  gateway-api: auto
  loadbalancer: auto
  gateway: auto
  cert-manager: auto
`, source)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func useHostAppArmorRoot(t *testing.T, root string) {
	t.Helper()
	previous := hostAppArmorRoot
	hostAppArmorRoot = root
	t.Cleanup(func() { hostAppArmorRoot = previous })
}

func useHostAppArmorEnsure(t *testing.T, run func(context.Context, hostapparmor.Options) (bool, error)) {
	t.Helper()
	previous := hostAppArmorEnsure
	hostAppArmorEnsure = run
	t.Cleanup(func() { hostAppArmorEnsure = previous })
}

func useEuid(t *testing.T, uid int) {
	t.Helper()
	previous := geteuid
	geteuid = func() int { return uid }
	t.Cleanup(func() { geteuid = previous })
}

func appArmorGrantBox(t *testing.T, body string) *seedbox.Seedbox {
	t.Helper()
	dir := t.TempDir()
	grantPath := filepath.Join(dir, "grant.yaml")
	if err := os.WriteFile(grantPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sb, err := seedbox.Load(grantPath, filepath.Join(dir, "values.yaml"))
	if err != nil {
		t.Fatalf("seedbox.Load: %v", err)
	}
	return sb
}

func TestConfigureEnsureOnlyOnManagedRootHost(t *testing.T) {
	cases := []struct {
		name        string
		source      bootstrap.Source
		pathsInNode bool
		euid        int
		wantCalled  bool
	}{
		{name: "root on a managed host", source: bootstrap.SourceK0sManaged, euid: 0, wantCalled: true},
		{name: "external cluster", source: bootstrap.SourceExternal, euid: 0},
		{name: "no record", source: "", euid: 0},
		{name: "non-root", source: bootstrap.SourceK0sManaged, euid: 1000},
		{name: "paths in node", source: bootstrap.SourceK0sManaged, euid: 0, pathsInNode: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := appArmorTestRoot(t, true, true)
			useHostAppArmorRoot(t, root)
			useEuid(t, tc.euid)
			called := 0
			var got hostapparmor.Options
			useHostAppArmorEnsure(t, func(_ context.Context, opts hostapparmor.Options) (bool, error) {
				called++
				got = opts
				return false, nil
			})
			var out bytes.Buffer
			recordPath := appArmorRecordPath(t, tc.source)
			if err := ensureConfigureAppArmor(context.Background(), recordPath, tc.pathsInNode, &say.Plain{W: &out}); err != nil {
				t.Fatalf("ensureConfigureAppArmor: %v", err)
			}
			if tc.wantCalled {
				if called != 1 {
					t.Fatalf("Ensure called %d times, want 1", called)
				}
				if got.Root != root {
					t.Fatalf("Ensure root = %q, want the test root %q", got.Root, root)
				}
			} else if called != 0 {
				t.Fatalf("Ensure called %d times, want none", called)
			}
			if out.Len() != 0 {
				t.Fatalf("an unchanged Ensure warned: %q", out.String())
			}
		})
	}
}

func TestConfigureEnsureLeavesARetiredK0sProfileAlone(t *testing.T) {
	root := appArmorTestRoot(t, true, true)
	useHostAppArmorRoot(t, root)
	useEuid(t, 0)
	previous := configureHostAppArmorRetired
	configureHostAppArmorRetired = func(context.Context) bool { return true }
	t.Cleanup(func() { configureHostAppArmorRetired = previous })
	called := 0
	useHostAppArmorEnsure(t, func(context.Context, hostapparmor.Options) (bool, error) {
		called++
		return true, nil
	})
	var out bytes.Buffer
	if err := ensureConfigureAppArmor(context.Background(), appArmorRecordPath(t, bootstrap.SourceK0sManaged), false, &say.Plain{W: &out}); err != nil {
		t.Fatalf("ensureConfigureAppArmor: %v", err)
	}
	if called != 0 {
		t.Fatalf("Ensure called %d times on a k0s that manages AppArmor", called)
	}
	if out.Len() != 0 {
		t.Fatalf("a retired k0s configure warned: %q", out.String())
	}
}

func TestConfigureEnsureChangedPrintsRestartWarning(t *testing.T) {
	root := appArmorTestRoot(t, true, true)
	useHostAppArmorRoot(t, root)
	useEuid(t, 0)
	useHostAppArmorEnsure(t, func(context.Context, hostapparmor.Options) (bool, error) {
		return true, nil
	})
	var out bytes.Buffer
	if err := ensureConfigureAppArmor(context.Background(), appArmorRecordPath(t, bootstrap.SourceK0sManaged), false, &say.Plain{W: &out}); err != nil {
		t.Fatalf("ensureConfigureAppArmor: %v", err)
	}
	want := "! " + testConfiguredAppArmorWarn + "\n"
	if out.String() != want {
		t.Fatalf("warning = %q, want %q", out.String(), want)
	}
}

func TestConfigureEnsureErrorStopsBeforeLoginAndTransientQuestions(t *testing.T) {
	root := appArmorTestRoot(t, true, true)
	useHostAppArmorRoot(t, root)
	useEuid(t, 0)
	refused := errors.New("apparmor_parser refused the profile")
	useHostAppArmorEnsure(t, func(context.Context, hostapparmor.Options) (bool, error) {
		return false, refused
	})
	login := false
	transient := false
	req := setup.ApplyOptions{
		Login: func(context.Context) error { login = true; return nil },
		AfterConfirm: func(context.Context) (map[string]any, error) {
			transient = true
			return nil, nil
		},
	}
	var out bytes.Buffer
	hook := afterConfirm(req, func(ctx context.Context) error {
		return ensureConfigureAppArmor(ctx, appArmorRecordPath(t, bootstrap.SourceK0sManaged), false, &say.Plain{W: &out})
	})
	_, err := hook(context.Background())
	if err == nil || !errors.Is(err, refused) {
		t.Fatalf("hook error = %v, want the Ensure failure", err)
	}
	if !strings.Contains(err.Error(), "apparmor_parser refused the profile") {
		t.Fatalf("hook error does not name the operation: %v", err)
	}
	if login || transient {
		t.Fatalf("after Ensure failed, login=%v transient=%v; want neither to have run", login, transient)
	}
}

func TestConfigureAppArmorEnsureRunsBeforeLoginAndTransientQuestions(t *testing.T) {
	root := appArmorTestRoot(t, true, true)
	useHostAppArmorRoot(t, root)
	useEuid(t, 0)
	var order []string
	useHostAppArmorEnsure(t, func(context.Context, hostapparmor.Options) (bool, error) {
		order = append(order, "ensure")
		return false, nil
	})
	req := setup.ApplyOptions{
		Login: func(context.Context) error {
			order = append(order, "login")
			return nil
		},
		AfterConfirm: func(context.Context) (map[string]any, error) {
			order = append(order, "after-confirm")
			return map[string]any{}, nil
		},
	}
	var out bytes.Buffer
	hook := afterConfirm(req, func(ctx context.Context) error {
		return ensureConfigureAppArmor(ctx, appArmorRecordPath(t, bootstrap.SourceK0sManaged), false, &say.Plain{W: &out})
	})
	if _, err := hook(context.Background()); err != nil {
		t.Fatalf("hook: %v", err)
	}
	if got, want := strings.Join(order, " "), "ensure login after-confirm"; got != want {
		t.Fatalf("order = %q, want %q", got, want)
	}
}

func TestExternalAppArmorWarningConditions(t *testing.T) {
	for _, source := range []bootstrap.Source{bootstrap.SourceExternal, bootstrap.SourceK0sManaged, ""} {
		for _, enabled := range []bool{true, false} {
			for _, restricted := range []bool{true, false} {
				for _, pathsInNode := range []bool{true, false} {
					name := fmt.Sprintf("source=%q enabled=%v restricted=%v paths=%v", source, enabled, restricted, pathsInNode)
					t.Run(name, func(t *testing.T) {
						root := appArmorTestRoot(t, enabled, restricted)
						useHostAppArmorRoot(t, root)
						var out bytes.Buffer
						if err := warnExternalAppArmor(appArmorRecordPath(t, source), pathsInNode, &say.Plain{W: &out}); err != nil {
							t.Fatalf("warnExternalAppArmor: %v", err)
						}
						want := ""
						if source == bootstrap.SourceExternal && enabled && restricted && !pathsInNode {
							want = "! " + testExternalAppArmorWarning + "\n"
						}
						if out.String() != want {
							t.Fatalf("warning = %q, want %q", out.String(), want)
						}
					})
				}
			}
		}
	}
}

func checkApplyAppArmorWarning(t *testing.T, source bootstrap.Source, enabled, restricted, pathsInNode, grant, loaded, dropin bool) {
	t.Helper()
	root := appArmorTestRoot(t, enabled, restricted)
	writeAppArmorLoaded(t, root, loaded)
	writeAppArmorDropIn(t, root, dropin)
	useHostAppArmorRoot(t, root)
	body := "namespace: testbox\n"
	if grant {
		body = "namespace: testbox\nglobal:\n  appArmor: true\n"
	}
	var out bytes.Buffer
	if err := warnApplyAppArmor(appArmorRecordPath(t, source), pathsInNode, appArmorGrantBox(t, body), &say.Plain{W: &out}); err != nil {
		t.Fatalf("warnApplyAppArmor: %v", err)
	}
	want := ""
	if !pathsInNode && source != "" && grant && !enabled {
		want = "! " + testGrantAppArmorWarning + "\n"
	}
	restrictedHost := !pathsInNode && enabled && restricted
	if restrictedHost && source == bootstrap.SourceExternal {
		want = "! " + testExternalAppArmorWarning + "\n"
	}
	if restrictedHost && source == bootstrap.SourceK0sManaged && (!grant || !loaded || !dropin) {
		want = "! " + testStaleAppArmorWarning + "\n"
	}
	if out.String() != want {
		t.Fatalf("warning = %q, want %q", out.String(), want)
	}
}

func TestApplyAppArmorWarningMatrix(t *testing.T) {
	sources := []bootstrap.Source{bootstrap.SourceExternal, bootstrap.SourceK0sManaged, ""}
	total := len(sources) * 2 * 2 * 2 * 2 * 2 * 2
	for i := 0; i < total; i++ {
		n := i
		bit := func() bool {
			v := n%2 == 1
			n /= 2
			return v
		}
		source := sources[n%len(sources)]
		n /= len(sources)
		enabled, restricted, pathsInNode, grant, loaded, dropin := bit(), bit(), bit(), bit(), bit(), bit()
		name := fmt.Sprintf("source=%q enabled=%v restricted=%v paths=%v grant=%v loaded=%v dropin=%v",
			source, enabled, restricted, pathsInNode, grant, loaded, dropin)
		t.Run(name, func(t *testing.T) {
			checkApplyAppArmorWarning(t, source, enabled, restricted, pathsInNode, grant, loaded, dropin)
		})
	}
}

// A broken box (grant appArmor true, host without the parser) gets one apply
// warning telling the user to run update, and apply writes no host file.
func TestApplyWarnsThatABrokenGrantNeedsUpdate(t *testing.T) {
	root := appArmorParserlessHost(t)
	useHostAppArmorRoot(t, root)
	recordPath := appArmorRecordPath(t, bootstrap.SourceK0sManaged)
	before := snapshotTree(t, root)
	var out bytes.Buffer
	if err := warnApplyAppArmor(recordPath, false, appArmorGrantBox(t, "namespace: testbox\nglobal:\n  appArmor: true\n"), &say.Plain{W: &out}); err != nil {
		t.Fatalf("warnApplyAppArmor: %v", err)
	}
	if want := "! " + testGrantAppArmorWarning + "\n"; out.String() != want {
		t.Fatalf("warning = %q, want %q", out.String(), want)
	}
	if got := snapshotTree(t, root); !equalTrees(before, got) {
		t.Fatalf("apply changed host files:\n before=%v\n after=%v", before, got)
	}
}

// apply is release-only: the warning only reads host state, and writes nothing.
func TestApplyAppArmorWarningWritesNoHostFiles(t *testing.T) {
	root := appArmorTestRoot(t, true, true)
	recordPath := appArmorRecordPath(t, bootstrap.SourceK0sManaged)
	useHostAppArmorRoot(t, root)
	ensureCalled := false
	useHostAppArmorEnsure(t, func(context.Context, hostapparmor.Options) (bool, error) {
		ensureCalled = true
		return false, nil
	})
	before := snapshotTree(t, root)
	beforeRecord, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := warnApplyAppArmor(recordPath, false, appArmorGrantBox(t, "namespace: testbox\n"), &say.Plain{W: &out}); err != nil {
		t.Fatalf("warnApplyAppArmor: %v", err)
	}
	if out.Len() == 0 {
		t.Fatal("a managed stale host printed no warning")
	}
	if ensureCalled {
		t.Fatal("apply called Ensure: apply is release-only")
	}
	if got := snapshotTree(t, root); !equalTrees(before, got) {
		t.Fatalf("apply changed host files:\n before=%v\n after=%v", before, got)
	}
	afterRecord, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(beforeRecord, afterRecord) {
		t.Fatal("apply changed the cluster record")
	}
}

func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[rel+"/"] = "dir"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func equalTrees(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

type updateSeedboxCase struct {
	name        string
	body        string
	hostEnabled bool
	pathsInNode bool
	check       bool
	wantChanged bool
	wantAnswer  bool
	wantContain string
}

func checkUpdateSeedboxCase(t *testing.T, tc updateSeedboxCase) {
	t.Helper()
	root := appArmorTestRoot(t, tc.hostEnabled, tc.hostEnabled)
	useHostAppArmorRoot(t, root)
	dir := t.TempDir()
	grantPath := filepath.Join(dir, "grant.yaml")
	if err := os.WriteFile(grantPath, []byte(tc.body), 0o600); err != nil {
		t.Fatal(err)
	}
	sb, change, err := updateSeedbox(grantPath, filepath.Join(dir, "values.yaml"), tc.pathsInNode, tc.check)
	if err != nil {
		t.Fatalf("updateSeedbox: %v", err)
	}
	if change.Rewritten != tc.wantChanged {
		t.Fatalf("Rewritten = %v, want %v", change.Rewritten, tc.wantChanged)
	}
	if got := grantAppArmor(sb); got != tc.wantAnswer {
		t.Fatalf("returned seedbox answer = %v, want %v", got, tc.wantAnswer)
	}
	data, err := os.ReadFile(grantPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "# keep this comment") {
		t.Fatalf("the splice lost a comment:\n%s", data)
	}
	if tc.wantContain != "" && !strings.Contains(string(data), tc.wantContain) {
		t.Fatalf("grant does not contain %q:\n%s", tc.wantContain, data)
	}
	if !tc.wantChanged && string(data) != tc.body {
		t.Fatalf("the grant was rewritten:\n--- before\n%s--- after\n%s", tc.body, data)
	}
	// The plan reads the grant from disk after the splice: the reloaded
	// seedbox sees the answer that was written.
	reloaded, err := seedbox.Load(grantPath, filepath.Join(dir, "values.yaml"))
	if err != nil {
		t.Fatalf("reload seedbox: %v", err)
	}
	if got := grantAppArmor(reloaded); got != tc.wantAnswer {
		t.Fatalf("reloaded seedbox answer = %v, want %v", got, tc.wantAnswer)
	}
}

func TestUpdateSeedboxSplicesAppArmorAnswer(t *testing.T) {
	base := `# root's grant
namespace: testbox

global:
  # keep this comment
  puid: 1000
  pgid: 1000
`
	withAnswer := strings.Replace(base, "  pgid: 1000\n", "  pgid: 1000\n  appArmor: true # old answer\n", 1)
	withFalse := strings.Replace(base, "  pgid: 1000\n", "  pgid: 1000\n  appArmor: false # old answer\n", 1)
	cases := []updateSeedboxCase{
		{
			name: "missing answer on a non-AppArmor host is not written",
			body: base, hostEnabled: false, wantAnswer: false,
		},
		{
			name: "missing answer on an AppArmor host writes true",
			body: base, hostEnabled: true, wantChanged: true, wantAnswer: true,
			wantContain: "  appArmor: true\n",
		},
		{
			name: "true answer on a non-AppArmor host writes explicit false",
			body: withAnswer, hostEnabled: false, wantChanged: true, wantAnswer: false,
			wantContain: "  appArmor: false # old answer\n",
		},
		{
			name: "true answer on an AppArmor host is not rewritten",
			body: withAnswer, hostEnabled: true, wantAnswer: true,
		},
		{
			name: "false answer on an AppArmor host writes true",
			body: withFalse, hostEnabled: true, wantChanged: true, wantAnswer: true,
			wantContain: "  appArmor: true # old answer\n",
		},
		{
			name: "explicit false on a non-AppArmor host is not rewritten",
			body: withFalse, hostEnabled: false, wantAnswer: false,
		},
		{
			name: "paths in node is false on an AppArmor host",
			body: withAnswer, hostEnabled: true, pathsInNode: true, wantChanged: true, wantAnswer: false,
			wantContain: "  appArmor: false # old answer\n",
		},
		{
			name: "a check writes nothing",
			body: base, hostEnabled: true, check: true, wantChanged: false, wantAnswer: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkUpdateSeedboxCase(t, tc)
		})
	}
}

func TestABrokenGrantHealsOnUpdate(t *testing.T) {
	useHostAppArmorRoot(t, appArmorParserlessHost(t))
	dir := t.TempDir()
	grantPath := filepath.Join(dir, "grant.yaml")
	body := "namespace: testbox\nglobal:\n  puid: 1000\n  pgid: 1000\n  appArmor: true\n"
	if err := os.WriteFile(grantPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	sb, change, err := updateSeedbox(grantPath, filepath.Join(dir, "values.yaml"), false, false)
	if err != nil {
		t.Fatalf("updateSeedbox: %v", err)
	}
	if !change.Changed || !change.Rewritten || !change.Before || change.After {
		t.Fatalf("change = %+v, want changed and rewritten true -> false", change)
	}
	if grantAppArmor(sb) {
		t.Fatal("the returned seedbox still answers true")
	}
	reloaded, err := seedbox.Load(grantPath, filepath.Join(dir, "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if grantAppArmor(reloaded) {
		t.Fatal("the grant still says appArmor: true after update")
	}
	var out bytes.Buffer
	(&say.Plain{W: &out}).Rows([]say.Row{appArmorOffRow()})
	got := out.String()
	if strings.Count(strings.TrimSpace(got), "\n") != 0 {
		t.Fatalf("the AppArmor notice is not one row:\n%s", got)
	}
	for _, want := range []string{"· AppArmor", "off", "pods will run without the runtime's default profile", "to turn it back on, install apparmor, restart the server and run `sudo box update`"} {
		if !strings.Contains(got, want) {
			t.Errorf("notice row missing %q:\n%s", want, got)
		}
	}
}

func TestUpdateCheckShowsTheBrokenGrantFlipWithoutWriting(t *testing.T) {
	useHostAppArmorRoot(t, appArmorParserlessHost(t))
	dir := t.TempDir()
	grantPath := filepath.Join(dir, "grant.yaml")
	body := "namespace: testbox\nglobal:\n  puid: 1000\n  pgid: 1000\n  appArmor: true\n"
	if err := os.WriteFile(grantPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, change, err := updateSeedbox(grantPath, filepath.Join(dir, "values.yaml"), false, true)
	if err != nil {
		t.Fatalf("updateSeedbox(check): %v", err)
	}
	if !change.Changed || change.Rewritten || !change.Before || change.After {
		t.Fatalf("change = %+v, want a reported but unwritten true -> false", change)
	}
	data, err := os.ReadFile(grantPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != body {
		t.Fatalf("--check rewrote the grant:\n%s", data)
	}
	var out bytes.Buffer
	reportAppArmorChange(&say.Plain{W: &out}, change)
	if !strings.Contains(out.String(), "AppArmor") || !strings.Contains(out.String(), "off") {
		t.Fatalf("--check does not show the AppArmor flip:\n%s", out.String())
	}
}

func TestExternalWarningsSurviveMissingParser(t *testing.T) {
	root := appArmorParserlessHost(t)
	useHostAppArmorRoot(t, root)
	var out bytes.Buffer
	if err := warnExternalAppArmor(appArmorRecordPath(t, bootstrap.SourceExternal), false, &say.Plain{W: &out}); err != nil {
		t.Fatalf("warnExternalAppArmor: %v", err)
	}
	if want := "! " + testExternalAppArmorWarning + "\n"; out.String() != want {
		t.Fatalf("external warning = %q, want %q", out.String(), want)
	}
	out.Reset()
	if err := warnApplyAppArmor(appArmorRecordPath(t, bootstrap.SourceExternal), false, appArmorGrantBox(t, "namespace: testbox\n"), &say.Plain{W: &out}); err != nil {
		t.Fatalf("warnApplyAppArmor: %v", err)
	}
	if want := "! " + testExternalAppArmorWarning + "\n"; out.String() != want {
		t.Fatalf("apply external warning = %q, want %q", out.String(), want)
	}
}

func TestUpdateRetiresAStaleBridgeOnAParserlessHost(t *testing.T) {
	root := appArmorParserlessHost(t)
	useHostAppArmorRoot(t, root)
	for _, rel := range []string{"etc/apparmor.d/s5n-runtime", "etc/systemd/system/k0scontroller.service.d/10-s5n-apparmor.conf"} {
		writeAppArmorFile(t, filepath.Join(root, rel), "stale\n")
	}
	useHostAppArmorEnsure(t, func(ctx context.Context, opts hostapparmor.Options) (bool, error) {
		opts.Run = func(context.Context, string, ...string) error { return nil }
		return hostapparmor.Ensure(ctx, opts)
	})
	rec := &bootstrap.Record{Source: bootstrap.SourceK0sManaged}
	if err := retireUnsupportedHostAppArmor(context.Background(), rec); err != nil {
		t.Fatalf("retireUnsupportedHostAppArmor: %v", err)
	}
	for _, rel := range []string{"etc/apparmor.d/s5n-runtime", "etc/systemd/system/k0scontroller.service.d/10-s5n-apparmor.conf"} {
		if _, err := os.Stat(filepath.Join(root, rel)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived the retirement: %v", rel, err)
		}
	}
}

func TestUpdateSeedboxRejectsAWriteErrorBeforeAnyMove(t *testing.T) {
	root := appArmorTestRoot(t, true, true)
	useHostAppArmorRoot(t, root)
	dir := t.TempDir()
	grantPath := filepath.Join(dir, "grant.yaml")
	// A flow mapping cannot be edited: the grant refuses a splice.
	body := "namespace: testbox\nglobal: {puid: 1000, pgid: 1000}\n"
	if err := os.WriteFile(grantPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := updateSeedbox(grantPath, filepath.Join(dir, "values.yaml"), false, false)
	if err == nil {
		t.Fatal("a grant that cannot be spliced was accepted")
	}
	if !strings.Contains(err.Error(), grantPath) {
		t.Fatalf("error = %v, want it to name %s", err, grantPath)
	}
	data, readErr := os.ReadFile(grantPath)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(data) != body {
		t.Fatalf("the failed splice rewrote the grant:\n%s", data)
	}
}

// A parser installed after containerd started changes nothing for containerd until it
// restarts, so turning the answer on then would leave every pod refused.
func TestTheAnswerWaitsForARestartAfterTheParserIsInstalled(t *testing.T) {
	booted := time.Now().Add(-time.Hour)
	old := hostAppArmorBooted
	hostAppArmorBooted = func() time.Time { return booted }
	t.Cleanup(func() { hostAppArmorBooted = old })
	// host is one whose parser is installed now, with containerd started that many
	// minutes after boot; 0 is a host where none runs.
	host := func(startedAfter int, profiles string) string {
		root := appArmorTestRoot(t, true, true)
		writeAppArmorFile(t, filepath.Join(root, "sys/kernel/security/apparmor/profiles"), profiles)
		if startedAfter > 0 {
			writeAppArmorFile(t, filepath.Join(root, "proc/42/stat"),
				fmt.Sprintf("42 (containerd) S 1%s %d 0\n", strings.Repeat(" 0", 17), startedAfter*60*100))
		}
		return root
	}
	missed := host(1, "docker-default (enforce)\n")
	supported := host(1, containerdLoaded)
	for name, tc := range map[string]struct {
		root                  string
		before, want, restart bool
	}{
		"off, containerd missed it":   {root: missed, restart: true},
		"off, containerd has it":      {root: supported, want: true},
		"on stays on when unproven":   {root: missed, before: true, want: true},
		"containerd started after it": {root: host(120, ""), want: true},
		"no containerd yet":           {root: host(0, ""), want: true},
		"off, no parser, no restart":  {root: appArmorParserlessHost(t)},
	} {
		t.Run(name, func(t *testing.T) {
			useHostAppArmorRoot(t, tc.root)
			answer, restart := appArmorAnswerFrom(tc.before, false)
			if answer != tc.want || restart != tc.restart {
				t.Fatalf("answer, restart = %v, %v; want %v, %v", answer, restart, tc.want, tc.restart)
			}
			dir := t.TempDir()
			grant := filepath.Join(dir, "grant.yaml")
			body := fmt.Sprintf("namespace: testbox\nglobal:\n  puid: 1000\n  pgid: 1000\n  appArmor: %v\n", tc.before)
			if err := os.WriteFile(grant, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := setupAppArmorAnswer(grant, filepath.Join(dir, "values.yaml"), false); got != tc.want {
				t.Fatalf("setup's answer = %v, want %v", got, tc.want)
			}
		})
	}
}
