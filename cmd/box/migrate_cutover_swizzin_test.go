package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/archive"
	"github.com/swizzin/s5n/internal/migrate/discover"
	"github.com/swizzin/s5n/internal/say"
)

// swizzinCutoverFixture builds the smallest swizzin-shaped host root that
// discovery, settle and cutover read: one qBittorrent app, nginx and units.
type swizzinCutoverFixture struct {
	root string
	out  string
}

func newSwizzinCutoverFixture(t *testing.T) *swizzinCutoverFixture {
	t.Helper()
	root := t.TempDir()
	f := &swizzinCutoverFixture{root: root, out: filepath.Join(t.TempDir(), "final.tar.gz")}
	write := func(logical, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(logical, "/")))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"/install", "/home/alice/torrents/qbittorrent", "/var/lib/swizzin/db"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(dir, "/"))), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, lock := range []string{"qbittorrent", "nginx"} {
		write("/install/."+lock+".lock", "")
	}
	write("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000:Alice:/home/alice:/bin/bash\n")
	write("/home/alice/.config/qBittorrent/qBittorrent.conf",
		"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/alice/torrents/qbittorrent/\n")
	write("/home/alice/torrents/qbittorrent/a.mkv", "data\n")
	write("/etc/nginx/apps/qbittorrent.conf", "location /qbittorrent {\n  proxy_pass http://127.0.0.1:8081;\n}\n")
	write("/etc/nginx/conf.d/alice.qbittorrent.conf", "upstream alice.qbittorrent {\n  server 127.0.0.1:8081;\n}\nlocation /qbittorrent {\n  proxy_pass http://alice.qbittorrent;\n}\n")
	write("/etc/systemd/system/nginx.service", "[Service]\nUser=root\nExecStart=/usr/sbin/nginx\n")
	write("/etc/systemd/system/qbittorrent@alice.service", "[Service]\nUser=%i\nExecStart=/usr/bin/qbittorrent-nox\n")
	return f
}

func (f *swizzinCutoverFixture) unitState(t *testing.T, lines string) {
	t.Helper()
	p := filepath.Join(f.root, "var", "lib", "swizzin", "unit-state")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *swizzinCutoverFixture) options(t *testing.T) cutoverOptions {
	t.Helper()
	hermeticSourceEnv(t)
	o := cutoverOptions{discoverOptions: readOf(t)}
	o.Root = f.root
	o.Source = "swizzin"
	o.Out = f.out
	o.NoPriorDiscover = true
	return o
}

func TestCutoverSwizzinRefusesWhileTheSourceRunsAndPrintsNginxFirst(t *testing.T) {
	f := newSwizzinCutoverFixture(t)
	f.unitState(t, "nginx.service active\nqbittorrent@alice.service inactive\n")
	o := f.options(t)
	var installCalled bool
	seams := cutoverSeams{
		install: func(context.Context, string, *migrateApplyFlags, say.Reporter) error {
			installCalled = true
			return nil
		},
	}
	reporter, text := recording()
	err := cutover(context.Background(), o, reporter, seams)
	if !errors.Is(err, errCutoverStillRunning) {
		t.Fatalf("cutover = %v, want errCutoverStillRunning", err)
	}
	if installCalled {
		t.Error("cutover continued into install while the source was running")
	}
	if _, err := os.Stat(f.out); !os.IsNotExist(err) {
		t.Errorf("a running swizzin cutover wrote a final snapshot: %v", err)
	}
	out := text.String()
	for _, want := range []string{
		"the source is still running",
		"stop nginx first: it holds ports 80 and 443",
		"$ sudo systemctl stop nginx",
		"$ sudo systemctl stop qbittorrent@alice.service",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal does not say %q:\n%s", want, out)
		}
	}
	nginxAt := strings.Index(out, "sudo systemctl stop nginx")
	qbitAt := strings.Index(out, "sudo systemctl stop qbittorrent@alice.service")
	if nginxAt < 0 || qbitAt < 0 || nginxAt > qbitAt {
		t.Errorf("nginx is not printed before the app unit:\n%s", out)
	}
	// The read is kept as a survey for the next cutover.
	entries, err := os.ReadDir(filepath.Dir(f.out))
	if err != nil {
		t.Fatal(err)
	}
	surveys := 0
	for _, e := range entries {
		if m, rerr := archive.Read(filepath.Join(filepath.Dir(f.out), e.Name())); rerr == nil && m.Mode == archive.ModeSurvey {
			surveys++
		}
	}
	if surveys != 1 {
		t.Errorf("running refusal wrote %d surveys, want one", surveys)
	}
}

func TestCutoverSwizzinStoppedWritesFinalAndContinuesToInstall(t *testing.T) {
	f := newSwizzinCutoverFixture(t)
	f.unitState(t, "nginx.service inactive\nqbittorrent@alice.service inactive\n")
	o := f.options(t)
	var installPath string
	seams := cutoverSeams{
		// keepBlockers would refuse a host that is not a live cluster; the
		// swizzin cutover must not call it.
		keep: keepBlockers,
		install: func(_ context.Context, path string, _ *migrateApplyFlags, _ say.Reporter) error {
			installPath = path
			return nil
		},
	}
	reporter, text := recording()
	if err := cutover(context.Background(), o, reporter, seams); err != nil {
		t.Fatalf("cutover: %v\n%s", err, text)
	}
	m, err := archive.Read(f.out)
	if err != nil {
		t.Fatalf("the final snapshot does not read: %v", err)
	}
	if m.Mode != archive.ModeFinal {
		t.Errorf("snapshot mode = %q, want final", m.Mode)
	}
	if installPath != f.out {
		t.Errorf("install path = %q, want %q (final snapshot then install)", installPath, f.out)
	}
	if strings.Contains(text.String(), "replace-cluster") {
		t.Errorf("the stopped swizzin path printed --replace-cluster advice:\n%s", text)
	}
}

func TestCutoverSwizzinUnknownRefusesBeforeFinalSnapshot(t *testing.T) {
	f := newSwizzinCutoverFixture(t)
	// No unit-state file under a fixture root makes the activity unknown.
	o := f.options(t)
	var installCalled bool
	seams := cutoverSeams{install: func(context.Context, string, *migrateApplyFlags, say.Reporter) error {
		installCalled = true
		return nil
	}}
	reporter, _ := recording()
	err := cutover(context.Background(), o, reporter, seams)
	if err == nil {
		t.Fatal("cutover accepted a swizzin source whose stop state is unknown")
	}
	for _, want := range []string{"cannot be proved", "unit state", f.root} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("unknown refusal = %v, want %q", err, want)
		}
	}
	if installCalled {
		t.Error("cutover continued into install with an unknown stop state")
	}
	if _, err := os.Stat(f.out); !os.IsNotExist(err) {
		t.Errorf("an unknown swizzin cutover wrote a final snapshot: %v", err)
	}
}

func TestCutoverSwizzinRefusesReplaceCluster(t *testing.T) {
	f := newSwizzinCutoverFixture(t)
	f.unitState(t, "nginx.service inactive\nqbittorrent@alice.service inactive\n")
	o := f.options(t)
	o.Replace = true
	reporter, _ := recording()
	err := cutover(context.Background(), o, reporter, cutoverSeams{})
	if err == nil || !strings.Contains(err.Error(), "--replace-cluster") || !strings.Contains(err.Error(), "no cluster") {
		t.Fatalf("cutover --replace-cluster on swizzin = %v, want a clear refusal", err)
	}
	if _, err := os.Stat(f.out); !os.IsNotExist(err) {
		t.Errorf("a refused swizzin --replace-cluster wrote a final snapshot: %v", err)
	}
}

func TestMigrateCutoverSwizzinHasNoEarlyRefusal(t *testing.T) {
	f := newSwizzinCutoverFixture(t)
	f.unitState(t, "nginx.service active\nqbittorrent@alice.service inactive\n")
	o := f.options(t)
	var out bytes.Buffer
	err := migrateCutover(context.Background(), o, &say.Plain{W: &out, Err: &out})
	if !errors.Is(err, errCutoverStillRunning) {
		t.Fatalf("migrateCutover swizzin = %v, want the running refusal, not an early not-available error", err)
	}
	if strings.Contains(out.String(), "not available yet") {
		t.Errorf("cutover still prints the old early refusal:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "sudo systemctl stop nginx") {
		t.Errorf("the stop recipe did not reach the operator:\n%s", out.String())
	}
}

func TestCutoverSwizzinRefusesFromDir(t *testing.T) {
	f := newSwizzinCutoverFixture(t)
	o := f.options(t)
	o.FromDir = t.TempDir()
	reporter, _ := recording()
	err := cutover(context.Background(), o, reporter, cutoverSeams{})
	if err == nil || !strings.Contains(err.Error(), "--from-dir") {
		t.Fatalf("swizzin cutover with --from-dir = %v, want the saved-manifests refusal", err)
	}
	if _, err := os.Stat(f.out); !os.IsNotExist(err) {
		t.Errorf("a refused swizzin cutover wrote a final snapshot: %v", err)
	}
}

// A swizzin read's Activity state is the proof for all three answers; the
// Kubernetes proof keeps its own shape.
var _ = discover.ActivityStopped

func TestCutoverSwizzinRefusesAnOlderAppBeforeAnythingStops(t *testing.T) {
	f := newSwizzinCutoverFixture(t)
	f.unitState(t, "nginx.service active\nqbittorrent@alice.service active\n")
	status := filepath.Join(f.root, "var", "lib", "dpkg", "status")
	if err := os.MkdirAll(filepath.Dir(status), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(status, []byte("Package: qbittorrent-nox\nStatus: install ok installed\nVersion: 99.1.0-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	o := f.options(t)
	reporter, text := recording()
	err := cutover(context.Background(), o, reporter, cutoverSeams{})
	if !errors.Is(err, errDowngrade) || !say.ReportedBy(err) {
		t.Fatalf("cutover = %v, want the printed downgrade refusal", err)
	}
	out := text.String()
	for _, want := range []string{"qbittorrent", "99.1 → ", "run the same command with --yolo", "nothing has moved"} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "systemctl stop") {
		t.Errorf("the refusal asks for the apps to be stopped:\n%s", out)
	}

	yolo := true
	o.apply = &migrateApplyFlags{yolo: &yolo}
	if err := cutover(context.Background(), o, reporter, cutoverSeams{}); !errors.Is(err, errCutoverStillRunning) {
		t.Fatalf("cutover --yolo = %v, want it to go on to the stop commands", err)
	}
}

func TestCutoverReadsTheValuesFileItIsGiven(t *testing.T) {
	o, err := cutoverFlags([]string{"--values", "/srv/pins.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if o.ValuesPath != "/srv/pins.yaml" {
		t.Errorf("the read uses %q, want the file --values names", o.ValuesPath)
	}
}
