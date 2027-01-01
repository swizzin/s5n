package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

const (
	testK0sUnit    = "[Service]\nExecStart=/usr/local/bin/k0s controller --single --kubelet-extra-args=--node-ip=192.0.2.10\n"
	testAddress6   = "2001:db8::10"
	testIPv6Subnet = "2001:db8::/64"
)

type sayNo struct{ asked []string }

func (s *sayNo) Ask(question string, _ bool) (bool, error) {
	s.asked = append(s.asked, question)
	return false, nil
}

func ipv6TestRun(t *testing.T, unit string) (ipv6Run, *strings.Builder) {
	t.Helper()
	dir := t.TempDir()
	config, err := os.ReadFile(filepath.Join("testdata", "k0s-ipv4.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"k0s.yaml": string(config), "unit": unit} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var screen strings.Builder
	return ipv6Run{
		engine: bootstrap.K0sIPv6{
			ConfigPath: filepath.Join(dir, "k0s.yaml"),
			UnitPath:   filepath.Join(dir, "unit"),
			Marker:     bootstrap.IPv6SetupPath(filepath.Join(dir, "cluster.yaml")),
		},
		uplink:    func() (bootstrap.Uplink, error) { return bootstrap.Uplink{Address6: testAddress6}, nil },
		confirm:   &sayNo{},
		bootstrap: func(context.Context) { t.Error("bootstrap ran") },
		domain:    "box.example.com",
		out:       &say.Plain{W: &screen, Err: &screen},
	}, &screen
}

func TestEnableIPv6AsksFirst(t *testing.T) {
	r, screen := ipv6TestRun(t, testK0sUnit)
	if err := r.run(t.Context()); !errors.Is(err, release.ErrCancelled) {
		t.Fatalf("got %v", err)
	}
	for _, want := range []string{"This server's IPv6 address is 2001:db8::10.", "Every app will restart. Your box will be down for a few minutes."} {
		if !strings.Contains(screen.String(), want) {
			t.Errorf("no %q in:\n%s", want, screen)
		}
	}
	if got := r.confirm.(*sayNo).asked; !slices.Equal(got, []string{"enable IPv6?"}) {
		t.Errorf("asked %q", got)
	}
}

func TestEnableIPv6NeedsAnIPv6Address(t *testing.T) {
	r, _ := ipv6TestRun(t, testK0sUnit)
	r.uplink = func() (bootstrap.Uplink, error) { return bootstrap.Uplink{Address: "192.0.2.10"}, nil }
	if err := r.run(t.Context()); err == nil || err.Error() != "no public IPv6 detected" {
		t.Fatalf("got %v", err)
	}
}

func TestManagedKubeconfig(t *testing.T) {
	record := func(source bootstrap.Source) string {
		path := filepath.Join(t.TempDir(), "cluster.yaml")
		mode := bootstrap.PlatformConfig{GatewayAPI: bootstrap.ModeAuto, LoadBalancer: bootstrap.ModeAuto, Gateway: bootstrap.ModeAuto, CertManager: bootstrap.ModeAuto}
		if err := (bootstrap.FilesystemRecords{Path: path}).Save(&bootstrap.Record{Source: source, Kubeconfig: "/k0s.conf", Platform: mode}); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if got, err := managedKubeconfig(record(bootstrap.SourceK0sManaged)); err != nil || got != "/k0s.conf" {
		t.Errorf("box's own cluster: %q, %v", got, err)
	}
	if _, err := managedKubeconfig(record(bootstrap.SourceExternal)); err == nil {
		t.Error("another cluster was accepted")
	}
	if _, err := managedKubeconfig(filepath.Join(t.TempDir(), "cluster.yaml")); err == nil {
		t.Error("a server with no box was accepted")
	}
}

func TestBootstrapGetsTheSameFlags(t *testing.T) {
	fs := flag.NewFlagSet(enableIPv6Cmd, flag.ContinueOnError)
	addEnableIPv6Flags(fs)
	if err := fs.Parse([]string{"--record", "/r", "--chart-repo", "oci://x", "--plain"}); err != nil {
		t.Fatal(err)
	}
	if got, want := bootstrapArgs(fs, "/k0s.conf"), []string{"--chart-repo=oci://x", "--plain=true", "--record=/r", "--kubeconfig=/k0s.conf", "--yes"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEnableIPv6TakesNoOtherCluster(t *testing.T) {
	fs := flag.NewFlagSet(enableIPv6Cmd, flag.ContinueOnError)
	addEnableIPv6Flags(fs)
	if fs.Lookup("kubeconfig") != nil {
		t.Error("--kubeconfig would delete another cluster's node")
	}
}

func TestIPv6LeavesAGuardThatIsOffAlone(t *testing.T) {
	record := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := (ipv6Guard{host: hostGuard{record: record}}).Open(t.Context(), []string{testIPv6Subnet}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(hostguard.Path(record)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the guard has a record now: %v", err)
	}
}

func TestStatusShowsAnInterruptedIPv6Setup(t *testing.T) {
	f := statusTest()
	before := statusCode(f)
	f.IPv6 = bootstrap.IPv6SetupInterrupted
	screen := statusScreenText(f)
	if !strings.Contains(screen, "setup interrupted") || !strings.Contains(screen, "sudo box enable-ipv6") || statusCode(f) != 1 {
		t.Errorf("exit %d:\n%s", statusCode(f), screen)
	}
	f.IPv6 = bootstrap.IPv6SetupRunning
	if screen := statusScreenText(f); !strings.Contains(screen, "enabling") || statusCode(f) != before {
		t.Errorf("exit %d:\n%s", statusCode(f), screen)
	}
}

func TestEnableIPv6RebuildsTheSavedTrustedUIDs(t *testing.T) {
	record := filepath.Join(t.TempDir(), "cluster.yaml")
	savedGuard(t, record, 0, 973, 1001)
	clusterRunsAs(t, []int{0, 973}, nil)
	var wrote hostguard.Spec
	g := ipv6Guard{host: hostGuard{record: record}, write: func(_ context.Context, spec hostguard.Spec) error {
		wrote = spec
		return nil
	}}
	if err := g.Open(t.Context(), []string{testIPv6Subnet}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wrote.Trusted, []int{0, 973}) || !slices.Equal(wrote.V6, []string{testIPv6Subnet}) {
		t.Errorf("wrote %+v", wrote)
	}
	if err := g.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wrote.Trusted, []int{0, 973}) || len(wrote.V6) != 0 {
		t.Errorf("going back to IPv4 wrote %+v", wrote)
	}
	clusterRunsAs(t, nil, errors.New("no proof"))
	if err := g.Close(t.Context()); err != nil || !slices.Equal(wrote.Trusted, []int{0, 973, 1001}) {
		t.Errorf("going back to IPv4 without the uids wrote %+v, %v", wrote, err)
	}
}
