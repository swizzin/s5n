package bootstrap

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// trimRunner records every command the trim runs and says what a test tells it to.
type trimRunner struct {
	calls []string
	fail  map[string]error
	out   string
}

func (r *trimRunner) Run(_ context.Context, path string, args ...string) ([]byte, error) {
	call := path + " " + strings.Join(args, " ")
	r.calls = append(r.calls, call)
	if err := r.fail[call]; err != nil {
		return []byte(r.out), err
	}
	return nil, nil
}

// trimReady answers readiness for the restart without a cluster.
type trimReady struct {
	calls int
	err   error
}

func (r *trimReady) Ready(context.Context) error {
	r.calls++
	return r.err
}

func (r *trimReady) NodeIPs(context.Context) ([]string, error) { return []string{"192.0.2.10"}, nil }

// trimMetrics reports the APIService present for its first calls, then gone.
type trimMetrics struct {
	calls   int
	present int
	err     error
}

func (m *trimMetrics) check(context.Context) (bool, error) {
	m.calls++
	return m.calls <= m.present, m.err
}

// trimFixture is one k0s box on a temp host: the unit systemd would read, box's k0s
// config, k0s's metrics manifests, and a fake clock, command runner and cluster.
type trimFixture struct {
	trim       K0sTrim
	run        *trimRunner
	ready      *trimReady
	metrics    *trimMetrics
	unitPath   string
	configPath string
	manifests  string
}

func newTrimFixture(t *testing.T, execStart string) *trimFixture {
	t.Helper()
	dir := t.TempDir()
	f := &trimFixture{
		unitPath:   filepath.Join(dir, "k0scontroller.service"),
		configPath: filepath.Join(dir, "k0s.yaml"),
		manifests:  filepath.Join(dir, "manifests", "metricserver"),
		run:        &trimRunner{fail: map[string]error{}},
		ready:      &trimReady{},
		metrics:    &trimMetrics{},
	}
	unit := "[Unit]\nDescription=k0s controller\n\n[Service]\nExecStart=" + execStart + "\n"
	if err := os.WriteFile(f.unitPath, []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.configPath, []byte(k0sNodeConfig(testNodeIP)), 0o644); err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(0, 0)
	f.trim = K0sTrim{
		UnitPath:       f.unitPath,
		ConfigPath:     f.configPath,
		Manifests:      f.manifests,
		Run:            f.run.Run,
		Ready:          f.ready,
		MetricsService: f.metrics.check,
		Timeout:        4 * time.Second,
		Interval:       time.Second,
		Now:            func() time.Time { return clock },
		Sleep:          func(d time.Duration) { clock = clock.Add(d) },
	}
	return f
}

// writeConfig puts a config at the box's path, for a test that wants an earlier box's
// bytes or an edit.
func (f *trimFixture) writeConfig(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(f.configPath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// makeManifests puts k0s's metrics-server manifests where the applier reads them.
func (f *trimFixture) makeManifests(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(f.manifests, 0o755); err != nil {
		t.Fatal(err)
	}
}

const trimUnitArgs = "/usr/local/bin/k0s controller --config=/etc/k0s/k0s.yaml --kubelet-extra-args=--node-ip=192.0.2.10 --single=true"

// The unit k0s install wrote is rewritten from its own command line: every flag it
// carries is passed on exactly, and the components are added beside them. An earlier
// box's config gets the two metrics keys in the same pass, and one restart covers both.
func TestK0sTrimKeepsEveryFlagTheUnitHas(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs)
	f.makeManifests(t)
	f.writeConfig(t, k0sNodeConfigBeforeMetrics(testNodeIP))
	f.metrics.present = 1

	res, err := f.trim.Trim(context.Background())
	if err != nil {
		t.Fatalf("trim: %v", err)
	}
	want := []string{
		"/usr/local/bin/k0s install controller --force --config=/etc/k0s/k0s.yaml" +
			" --kubelet-extra-args=--node-ip=192.0.2.10 --single=true" +
			" --disable-components=metrics-server,autopilot,update-prober",
		"systemctl daemon-reload",
		"systemctl restart k0scontroller",
	}
	if got := strings.Join(f.run.calls, "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("commands =\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
	if f.ready.calls != 1 {
		t.Errorf("readiness asked %d times, want once after the restart", f.ready.calls)
	}
	config, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(config) != k0sNodeConfig(testNodeIP) {
		t.Errorf("the config was not rewritten:\n%s", config)
	}
	if _, err := os.Stat(f.manifests); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("k0s's metrics manifests are still there: %v", err)
	}
	if !res.Changed || !res.Components || !res.Config || res.ConfigEdit != "" {
		t.Errorf("the trim says %+v, want the unit, the config and the manifests", res)
	}
}

// A unit that already carries every component, a current config and a host with no
// metrics manifests is the one state this step leaves completely alone.
func TestK0sTrimDoesNothingWhereTheUnitAlreadyHasThem(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs+" --disable-components=metrics-server,autopilot,update-prober")
	res, err := f.trim.Trim(context.Background())
	if err != nil {
		t.Fatalf("trim: %v", err)
	}
	if len(f.run.calls) != 0 {
		t.Errorf("ran %v, want nothing", f.run.calls)
	}
	if f.ready.calls != 0 || f.metrics.calls != 0 {
		t.Errorf("asked the cluster, want nothing: ready %d, metrics %d", f.ready.calls, f.metrics.calls)
	}
	if res.Changed || res.Components || res.Config || res.ConfigEdit != "" {
		t.Errorf("the trim says it changed something on a box already trimmed: %+v", res)
	}
}

// The config alone is one restart: the unit is left as it is, and the keys land before
// k0s reads them again.
func TestK0sTrimRestartsOnceForTheConfigAlone(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs+" --disable-components=metrics-server,autopilot,update-prober")
	f.writeConfig(t, k0sNodeConfigBeforeMetrics(testNodeIP))

	res, err := f.trim.Trim(context.Background())
	if err != nil {
		t.Fatalf("trim: %v", err)
	}
	if got, want := strings.Join(f.run.calls, "\n"), "systemctl daemon-reload\nsystemctl restart k0scontroller"; got != want {
		t.Errorf("commands = %q, want %q", got, want)
	}
	config, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(config) != k0sNodeConfig(testNodeIP) {
		t.Errorf("the config was not rewritten:\n%s", config)
	}
	if !res.Changed || res.Components || !res.Config || res.ConfigEdit != "" {
		t.Errorf("the trim says %+v, want the config rewrite and no note", res)
	}
}

// A config that is neither template is the operator's: it is left byte for byte, and the
// one note names the two keys they can add.
func TestK0sTrimLeavesAnEditedConfigAndNamesTheKeys(t *testing.T) {
	edited := strings.Replace(k0sNodeConfig(testNodeIP), "name: k0s", "name: mine", 1)
	f := newTrimFixture(t, trimUnitArgs+" --disable-components=metrics-server,autopilot,update-prober")
	f.writeConfig(t, edited)

	res, err := f.trim.Trim(context.Background())
	if err != nil {
		t.Fatalf("trim: %v", err)
	}
	if len(f.run.calls) != 0 {
		t.Errorf("ran %v, want nothing", f.run.calls)
	}
	config, err := os.ReadFile(f.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(config) != edited {
		t.Error("the trim rewrote a config box did not write")
	}
	for _, key := range []string{"kuberouter.metricsPort", "kubeProxy.metricsBindAddress"} {
		if !strings.Contains(res.ConfigEdit, key) {
			t.Errorf("the note does not name %s: %q", key, res.ConfigEdit)
		}
	}
	if res.Changed || res.Components || res.Config {
		t.Errorf("the trim says it changed something on an edited config: %+v", res)
	}
}

// A run that wrote the flag and stopped before restarting leaves the manifests behind;
// the next run restarts k0s and finishes, without reinstalling the unit.
func TestK0sTrimFinishesACutShortRun(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs+" --disable-components=metrics-server,autopilot,update-prober")
	f.makeManifests(t)
	f.metrics.present = 1

	res, err := f.trim.Trim(context.Background())
	if err != nil {
		t.Fatalf("trim: %v", err)
	}
	for _, call := range f.run.calls {
		if strings.Contains(call, " install ") {
			t.Errorf("reinstalled the unit that already carries the flag: %s", call)
		}
	}
	if got, want := strings.Join(f.run.calls, "\n"), "systemctl daemon-reload\nsystemctl restart k0scontroller"; got != want {
		t.Errorf("commands = %q, want %q", got, want)
	}
	if !res.Changed || !res.Components || res.Config || res.ConfigEdit != "" {
		t.Errorf("the trim says %+v, want the removal only", res)
	}
	if _, err := os.Stat(f.manifests); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("k0s's metrics manifests are still there: %v", err)
	}
}

// A components flag already in the unit is kept and merged, never duplicated: it may
// hold a choice the operator made, and every component box wants is added once.
func TestK0sTrimMergesAComponentsFlagAlreadyThere(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs+" --disable-components=konnectivity,metrics-server")
	f.makeManifests(t)

	if _, err := f.trim.Trim(context.Background()); err != nil {
		t.Fatalf("trim: %v", err)
	}
	want := "--disable-components=konnectivity,metrics-server,autopilot,update-prober"
	if len(f.run.calls) == 0 || !strings.Contains(f.run.calls[0], want) {
		t.Fatalf("commands = %v, want the merged flag %q", f.run.calls, want)
	}
	if strings.Count(f.run.calls[0], "--disable-components") != 1 {
		t.Errorf("the command repeats --disable-components: %s", f.run.calls[0])
	}
}

// A unit box cannot read as a controller command is one refusal, and nothing runs.
func TestK0sTrimRefusesAUnitItCannotUse(t *testing.T) {
	for _, tc := range []struct {
		name      string
		execStart string
		want      string
	}{
		{"not a controller", "/usr/local/bin/k0s worker", "does not run k0s controller"},
		{"nothing to run", "", "ExecStart runs nothing"},
		{"an unclosed quote", `/usr/local/bin/k0s controller "--config=/etc/k0s/k0s.yaml`, "unclosed"},
		{"a flag with no value", "/usr/local/bin/k0s controller --config=/etc/k0s/k0s.yaml --disable-components", "names no component"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrimFixture(t, tc.execStart)
			f.makeManifests(t)
			if _, err := f.trim.Trim(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if len(f.run.calls) != 0 {
				t.Errorf("ran %v, want nothing", f.run.calls)
			}
			if _, err := os.Stat(f.manifests); err != nil {
				t.Errorf("the refusal removed k0s's manifests: %v", err)
			}
		})
	}
}

// A unit that is not there is an error, not a box with nothing to do: the record said
// box installed this k0s, so its unit is missing for a reason worth reporting.
func TestK0sTrimFailsOnAUnitThatIsNotThere(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs)
	f.trim.UnitPath = filepath.Join(t.TempDir(), "absent.service")
	if _, err := f.trim.Trim(context.Background()); err == nil {
		t.Fatal("trim succeeded with no unit, want a failure")
	}
	if len(f.run.calls) != 0 {
		t.Errorf("ran %v, want nothing", f.run.calls)
	}
}

// The removal goes through a handle on the directory that holds k0s's manifests: a
// name swapped for a link is refused, and nothing behind it is deleted.
func TestK0sTrimDoesNotFollowALinkForTheManifests(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs+" --disable-components=metrics-server,autopilot,update-prober")
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(elsewhere, "metricserver"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(elsewhere, "metricserver", "keep")
	if err := os.WriteFile(marker, []byte("k0s's"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Dir(f.manifests)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.trim.Trim(context.Background()); err == nil {
		t.Fatal("trim followed a link to k0s's manifests, want a refusal")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the trim deleted what the link pointed at: %v", err)
	}
}

// The API's readiness is a deadline: a controller that never comes back fails the wait
// naming the budget, and the manifests are left for the next run.
func TestK0sTrimWaitsForTheAPIWithinItsBudget(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs)
	f.makeManifests(t)
	f.ready.err = errors.New("connection refused")

	_, err := f.trim.Trim(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not ready 4s after the restart") {
		t.Fatalf("err = %v, want the deadline named", err)
	}
	if f.ready.calls != 5 {
		t.Errorf("readiness asked %d times, want 5 (t=0 through t=4s)", f.ready.calls)
	}
	if _, err := os.Stat(f.manifests); err != nil {
		t.Errorf("the failed wait removed the manifests: %v", err)
	}
}

// The APIService is a second deadline: k0s's applier deletes it within thirty seconds,
// and a box where it stays is one warning, not an endless wait.
func TestK0sTrimWaitsForTheMetricsAPIServiceWithinItsBudget(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs)
	f.makeManifests(t)
	f.metrics.present = 1 << 20

	_, err := f.trim.Trim(context.Background())
	if err == nil || !strings.Contains(err.Error(), "still registered 4s after") {
		t.Fatalf("err = %v, want the deadline named", err)
	}
	if f.metrics.calls != 5 {
		t.Errorf("the APIService was read %d times, want 5", f.metrics.calls)
	}
	if _, err := os.Stat(f.manifests); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the manifests were not removed: %v", err)
	}
}

// A failed k0s install is one error that quotes what k0s said, and nothing else runs.
func TestK0sTrimQuotesAFailedInstall(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs)
	f.makeManifests(t)
	call := "/usr/local/bin/k0s install controller --force --config=/etc/k0s/k0s.yaml" +
		" --kubelet-extra-args=--node-ip=192.0.2.10 --single=true" +
		" --disable-components=metrics-server,autopilot,update-prober"
	f.run.fail[call] = errors.New("exit status 1")
	f.run.out = "Error: unknown flag: --single\n"

	_, err := f.trim.Trim(context.Background())
	if err == nil || !strings.Contains(err.Error(), "unknown flag: --single") {
		t.Fatalf("err = %v, want k0s's own line quoted", err)
	}
	if len(f.run.calls) != 1 {
		t.Errorf("ran %v after a failed install, want only the install", f.run.calls)
	}
}

// A check answers from the unit and the config alone, and reads nothing else.
func TestK0sTrimNeededReadsTheUnit(t *testing.T) {
	f := newTrimFixture(t, trimUnitArgs)
	needed, err := K0sTrimNeeded(f.unitPath, f.configPath)
	if err != nil || !needed {
		t.Fatalf("K0sTrimNeeded = %v, %v; want the unit trimmed", needed, err)
	}
	// The unit is current; an earlier box's config alone still needs the update.
	f.writeConfig(t, k0sNodeConfigBeforeMetrics(testNodeIP))
	if err := os.WriteFile(f.unitPath, []byte("ExecStart="+trimUnitArgs+" --disable-components=metrics-server,autopilot,update-prober\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	needed, err = K0sTrimNeeded(f.unitPath, f.configPath)
	if err != nil || !needed {
		t.Fatalf("K0sTrimNeeded = %v, %v; want the config keys", needed, err)
	}
	// Both current: nothing to plan.
	f.writeConfig(t, k0sNodeConfig(testNodeIP))
	needed, err = K0sTrimNeeded(f.unitPath, f.configPath)
	if err != nil || needed {
		t.Fatalf("K0sTrimNeeded = %v, %v; want nothing to do", needed, err)
	}
	// An operator's config is a warning, not a planned change.
	f.writeConfig(t, "apiVersion: k0s.k0sproject.io/v1beta1\nkind: ClusterConfig\n")
	if needed, err = K0sTrimNeeded(f.unitPath, f.configPath); err != nil || needed {
		t.Fatalf("K0sTrimNeeded = %v, %v; want nothing planned for an edited config", needed, err)
	}
	if _, err := K0sTrimNeeded(filepath.Join(t.TempDir(), "absent.service"), f.configPath); err == nil {
		t.Fatal("K0sTrimNeeded accepted a unit that is not there")
	}
}

// systemd's line is split the way systemd splits it, so a path with a space survives as
// one argument.
func TestSplitExecStartReadsSystemdsQuoting(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
	}{
		{`/usr/local/bin/k0s controller --config=/etc/k0s/k0s.yaml`, []string{"/usr/local/bin/k0s", "controller", "--config=/etc/k0s/k0s.yaml"}},
		{`"/opt/k0s dir/k0s" controller "--config=/etc/k0s/my config.yaml"`, []string{"/opt/k0s dir/k0s", "controller", "--config=/etc/k0s/my config.yaml"}},
		{`/usr/local/bin/k0s controller --name='a b'`, []string{"/usr/local/bin/k0s", "controller", "--name=a b"}},
		{`/usr/local/bin/k0s controller ""`, []string{"/usr/local/bin/k0s", "controller", ""}},
	} {
		got, err := splitExecStart(tc.line)
		if err != nil {
			t.Fatalf("split %q: %v", tc.line, err)
		}
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Errorf("split %q = %q, want %q", tc.line, got, tc.want)
		}
	}
}

// TestK0sTrimWaitsOnTheAPIServiceK0sRegisters: an APIService is named <version>.<group>,
// and a wait on any other name reads 404 at once and calls a present metrics API gone.
func TestK0sTrimWaitsOnTheAPIServiceK0sRegisters(t *testing.T) {
	const want = "/apis/apiregistration.k8s.io/v1/apiservices/v1beta1.metrics.k8s.io"
	if metricsAPIServicePath != want {
		t.Fatalf("the wait reads %s, want %s", metricsAPIServicePath, want)
	}
}
