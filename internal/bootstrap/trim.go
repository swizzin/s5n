package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/wait"
)

// K0sUnitPath is the unit `k0s install controller` writes, k0s's own name.
const K0sUnitPath = "/etc/systemd/system/k0scontroller.service"

// The one directory k0s's manifest applier reads metrics-server from, and the APIService
// its deletion removes: both named exactly, never searched for. An APIService is named
// <version>.<group>; k0s v1.37.2+k0s.1 registers metrics-server's as v1beta1.
const (
	k0sMetricsManifests  = "/var/lib/k0s/manifests/metricserver"
	k0sMetricsAPIService = "v1beta1.metrics.k8s.io"
	k0sControllerUnit    = "k0scontroller"
)

// The trim's two waits: a k0s restart answers ready in seconds on a warm host, and
// k0s's applier deletes a removed component's objects within thirty seconds.
const (
	DefaultTrimTimeout  = 2 * time.Minute
	DefaultTrimInterval = 2 * time.Second
)

// K0sTrimResult is what one pass over a k0s box changed: the unit or config rewritten,
// k0s restarted, or the objects k0s deployed for the components removed.
type K0sTrimResult struct {
	// Changed is whether this run did any of that. False is a box already trimmed.
	Changed bool
	// Components is whether this run turned the unused components off: the unit
	// rewritten, or what k0s deployed for them removed.
	Components bool
	// Config is whether this run added the two metrics keys to box's own config.
	Config bool
	// ConfigEdit is why box left the k0s config alone: it is neither template, so it is
	// somebody's file, and the sentence names the two keys to add by hand.
	ConfigEdit string
}

// K0sTrim turns off the k0s components box never uses on a k0s box box installed, and
// adds the two metrics keys to the config while it is box's own. The unit's own flags are
// kept exactly: what it re-runs is the command systemd runs, with the flag added, never a
// fresh detection. The zero value is usable; every field exists so a test replaces one
// piece without a host.
type K0sTrim struct {
	// UnitPath, ConfigPath and Manifests are k0s's unit, its config and the directory
	// its applier reads metrics-server from. Empty means the constants.
	UnitPath, ConfigPath, Manifests string
	// ReadFile, Run, Exists, RemoveTree, WriteFile and Ready are the host's half.
	ReadFile   func(string) ([]byte, error)
	Run        func(ctx context.Context, path string, args ...string) ([]byte, error)
	Exists     func(string) (bool, error)
	RemoveTree func(string) (bool, error)
	WriteFile  func(path string, data []byte, mode os.FileMode) error
	Ready      Readiness
	// MetricsService reports whether the metrics.k8s.io APIService is registered.
	MetricsService func(ctx context.Context) (bool, error)
	Timeout        time.Duration
	Interval       time.Duration
	Now            func() time.Time
	Sleep          func(time.Duration)
}

// Trim adds the flag to the unit when it is not there, the two metrics keys to a config
// that is box's earlier bytes, restarts k0s once for either, and removes what k0s
// deployed for metrics-server before. A box already carrying both and with no metrics
// manifests is untouched, and says nothing.
func (t K0sTrim) Trim(ctx context.Context) (K0sTrimResult, error) {
	var res K0sTrimResult
	unit, err := t.readFile(t.unitPath())
	if err != nil {
		return res, fmt.Errorf("read %s: %w", t.unitPath(), err)
	}
	argv, err := unitExecArgs(unit)
	if err != nil {
		return res, fmt.Errorf("%s: %w", t.unitPath(), err)
	}
	args, done, err := k0sTrimArgs(argv)
	if err != nil {
		return res, fmt.Errorf("%s: %w", t.unitPath(), err)
	}

	configChanged := false
	config, err := t.readFile(t.configPath())
	if err != nil {
		res.ConfigEdit = fmt.Sprintf("box could not read %s: %v", t.configPath(), err)
	} else if next, outcome := k0sConfigMetrics(config); outcome == k0sConfigOlder {
		if err := t.writeFile(t.configPath(), next, 0o644); err != nil {
			return res, fmt.Errorf("write %s: %w", t.configPath(), err)
		}
		configChanged = true
		res.Config = true
	} else if outcome == k0sConfigEdited {
		res.ConfigEdit = fmt.Sprintf("%s is not box's, so box left it; set network.kuberouter.metricsPort to 0 and network.kubeProxy.metricsBindAddress to 127.0.0.1:10249", t.configPath())
	}

	// A flag in the file does not prove the running controller took it, so the one
	// state still to fix is checked before: metrics-server's manifests.
	present, err := t.exists(t.manifestsPath())
	if err != nil {
		return res, err
	}
	if !done {
		run := t.runner()
		out, err := run(ctx, argv[0], args...)
		if err != nil {
			return res, fmt.Errorf("k0s install controller with the components off: %v%s", err, quoteSaid(out))
		}
		res.Components = true
	}
	if !done || present || configChanged {
		if err := t.restart(ctx); err != nil {
			return res, err
		}
	}
	if present {
		removed, err := t.removeTree(t.manifestsPath())
		if err != nil {
			return res, err
		}
		res.Components = res.Components || removed
		if removed {
			if err := t.waitMetricsGone(ctx); err != nil {
				return res, err
			}
		}
	}
	res.Changed = res.Components || res.Config
	return res, nil
}

// unitExecArgs is the argv the unit's ExecStart line runs, parsed the way systemd
// splits it: whitespace between words, quotes around one.
func unitExecArgs(unit []byte) ([]string, error) {
	for _, line := range strings.Split(string(unit), "\n") {
		value, ok := strings.CutPrefix(strings.TrimRight(line, "\r"), "ExecStart=")
		if !ok {
			continue
		}
		args, err := splitExecStart(value)
		if err != nil {
			return nil, err
		}
		if len(args) == 0 {
			return nil, errors.New("ExecStart runs nothing")
		}
		return args, nil
	}
	return nil, errors.New("the unit has no ExecStart line")
}

// splitExecStart splits one systemd command line. k0s writes none of the escapes, only
// the quoting a path with a space needs.
func splitExecStart(line string) ([]string, error) {
	var (
		args    []string
		word    strings.Builder
		quote   rune
		started bool
		escaped bool
	)
	end := func() {
		if started {
			args = append(args, word.String())
			word.Reset()
			started = false
		}
	}
	for _, r := range line {
		switch {
		case escaped:
			word.WriteRune(r)
			started, escaped = true, false
		case r == '\\':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			started = true
		case r == '"' || r == '\'':
			quote, started = r, true
		case r == ' ' || r == '\t':
			end()
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("ExecStart has an unclosed %q", string(quote))
	}
	if escaped {
		return nil, errors.New("ExecStart ends in a backslash")
	}
	end()
	return args, nil
}

// k0sTrimArgs is the `k0s install` command that rewrites the unit with the components
// off, keeping every flag the unit already runs with. done means the unit already
// carries all of them.
func k0sTrimArgs(argv []string) (args []string, done bool, err error) {
	if len(argv) < 2 || argv[1] != k0sControllerSubcommand {
		return nil, false, errors.New("the unit does not run k0s controller")
	}
	flags := argv[2:]
	rest := make([]string, 0, len(flags))
	var have []string
	for i := 0; i < len(flags); i++ {
		name, value, assigned := strings.Cut(flags[i], "=")
		if name != "--disable-components" {
			rest = append(rest, flags[i])
			continue
		}
		if !assigned {
			if i+1 >= len(flags) {
				return nil, false, errors.New("--disable-components names no component")
			}
			i++
			value = flags[i]
		}
		for _, component := range strings.Split(value, ",") {
			if component = strings.TrimSpace(component); component != "" {
				have = append(have, component)
			}
		}
	}
	missing := false
	for _, component := range K0sDisabledComponents {
		if !slices.Contains(have, component) {
			missing = true
			have = append(have, component)
		}
	}
	if !missing {
		return nil, true, nil
	}
	args = append([]string{k0sInstallSubcommand, k0sControllerSubcommand, "--force"}, rest...)
	return append(args, "--disable-components="+strings.Join(have, ",")), false, nil
}

// K0sTrimNeeded reports whether the unit or the config still needs this update: the
// components flag, or the two metrics keys. Empty paths are the constants; it runs
// nothing.
func K0sTrimNeeded(unitPath, configPath string) (bool, error) {
	if unitPath == "" {
		unitPath = K0sUnitPath
	}
	unit, err := os.ReadFile(unitPath)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", unitPath, err)
	}
	argv, err := unitExecArgs(unit)
	if err != nil {
		return false, fmt.Errorf("%s: %w", unitPath, err)
	}
	if _, done, err := k0sTrimArgs(argv); err != nil {
		return false, fmt.Errorf("%s: %w", unitPath, err)
	} else if !done {
		return true, nil
	}
	if configPath == "" {
		configPath = K0sConfigPath
	}
	config, err := os.ReadFile(configPath)
	if err != nil {
		return false, nil
	}
	_, outcome := k0sConfigMetrics(config)
	return outcome == k0sConfigOlder, nil
}

// restart makes systemd read the rewritten unit and start it, then waits for the API
// the controller serves.
func (t K0sTrim) restart(ctx context.Context) error {
	run := t.runner()
	if out, err := run(ctx, "systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl daemon-reload: %v%s", err, quoteSaid(out))
	}
	if out, err := run(ctx, "systemctl", "restart", k0sControllerUnit); err != nil {
		return fmt.Errorf("systemctl restart %s: %v%s", k0sControllerUnit, err, quoteSaid(out))
	}
	return t.waitReady(ctx)
}

// waitReady polls the API until it answers or the budget runs out, keeping the last
// refusal so the failure says what was wrong.
func (t K0sTrim) waitReady(ctx context.Context) error {
	timeout, interval := t.bounds()
	ready := t.Ready
	if ready == nil {
		ready = APIReadiness{ConfigPath: K0sAdminConfig}
	}
	var last error
	waited, err := wait.UntilClock(ctx, wait.Clock{Now: t.Now, Sleep: t.Sleep}, timeout, interval,
		func(ctx context.Context) (bool, error) {
			last = ready.Ready(ctx)
			return last == nil, nil
		})
	if err != nil {
		return err
	}
	if waited.Done {
		return nil
	}
	return fmt.Errorf("the k0s API is not ready %s after the restart: %w", timeout, last)
}

// waitMetricsGone waits until the APIService k0s registered for metrics-server is gone;
// a refused read is retried like a present one, and the last is what a timeout names.
func (t K0sTrim) waitMetricsGone(ctx context.Context) error {
	timeout, interval := t.bounds()
	present := t.MetricsService
	if present == nil {
		present = metricsAPIServicePresent
	}
	var last error
	waited, err := wait.UntilClock(ctx, wait.Clock{Now: t.Now, Sleep: t.Sleep}, timeout, interval,
		func(ctx context.Context) (bool, error) {
			ok, err := present(ctx)
			last = err
			return err == nil && !ok, nil
		})
	if err != nil {
		return err
	}
	if waited.Done {
		return nil
	}
	reason := "it is still registered"
	if last != nil {
		reason = last.Error()
	}
	return fmt.Errorf("the metrics API is still registered %s after its manifests were removed: %s", timeout, reason)
}

// metricsAPIServicePath is the one APIService the wait reads: a name the API server
// does not have answers 404, which the wait would take for "gone".
const metricsAPIServicePath = "/apis/apiregistration.k8s.io/v1/apiservices/" + k0sMetricsAPIService

// metricsAPIServicePresent asks the API server k0s wrote the admin kubeconfig for
// whether metrics.k8s.io is still registered.
func metricsAPIServicePresent(ctx context.Context) (bool, error) {
	data, err := os.ReadFile(K0sAdminConfig)
	if err != nil {
		return false, err
	}
	client, base, err := kubeClient(data, 10*time.Second)
	if err != nil {
		return false, err
	}
	body, status, err := get(ctx, client, base+metricsAPIServicePath)
	if err != nil {
		return false, err
	}
	switch status {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	default:
		return false, fmt.Errorf("%d: %s", status, firstLine(body))
	}
}

// manifestsPresent reports whether k0s's metrics-server manifests are still there,
// resolved from a handle on the directory that holds them.
func k0sManifestsPresent(path string) (bool, error) {
	at, err := openK0sParent(path)
	if at == nil {
		return false, err
	}
	defer at.Close()
	if _, err := at.Root().Lstat(filepath.Base(filepath.Clean(path))); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, at.Err(filepath.Base(filepath.Clean(path)), err)
	}
	return true, nil
}

// removeK0sTree deletes path and everything under it, resolved from a handle on the
// directory that holds it: a name swapped for a link is removed as the link, never
// followed.
func removeK0sTree(path string) (bool, error) {
	present, err := k0sManifestsPresent(path)
	if err != nil || !present {
		return false, err
	}
	at, err := openK0sParent(path)
	if at == nil {
		return false, err
	}
	defer at.Close()
	base := filepath.Base(filepath.Clean(path))
	if err := at.Root().RemoveAll(base); err != nil {
		return false, at.Err(base, err)
	}
	return true, nil
}

// openK0sParent opens the directory holding a k0s path. A missing directory is not an
// error for the caller that asked and got no handle: there is nothing there.
func openK0sParent(path string) (*safefs.Anchor, error) {
	at, err := safefs.OpenAnchor(filepath.Dir(filepath.Clean(path)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return at, err
}

func (t K0sTrim) bounds() (timeout, interval time.Duration) {
	timeout, interval = t.Timeout, t.Interval
	if timeout <= 0 {
		timeout = DefaultTrimTimeout
	}
	if interval <= 0 {
		interval = DefaultTrimInterval
	}
	return timeout, interval
}

func (t K0sTrim) unitPath() string {
	if t.UnitPath != "" {
		return t.UnitPath
	}
	return K0sUnitPath
}

func (t K0sTrim) manifestsPath() string {
	if t.Manifests != "" {
		return t.Manifests
	}
	return k0sMetricsManifests
}

func (t K0sTrim) configPath() string {
	if t.ConfigPath != "" {
		return t.ConfigPath
	}
	return K0sConfigPath
}

func (t K0sTrim) readFile(path string) ([]byte, error) {
	if t.ReadFile != nil {
		return t.ReadFile(path)
	}
	return os.ReadFile(path)
}

func (t K0sTrim) runner() func(context.Context, string, ...string) ([]byte, error) {
	if t.Run != nil {
		return t.Run
	}
	return ExecRunner{}.Run
}

func (t K0sTrim) exists(path string) (bool, error) {
	if t.Exists != nil {
		return t.Exists(path)
	}
	return k0sManifestsPresent(path)
}

func (t K0sTrim) removeTree(path string) (bool, error) {
	if t.RemoveTree != nil {
		return t.RemoveTree(path)
	}
	return removeK0sTree(path)
}

func (t K0sTrim) writeFile(path string, data []byte, mode os.FileMode) error {
	if t.WriteFile != nil {
		return t.WriteFile(path, data, mode)
	}
	return atomicfile.Write(path, data, mode)
}

// quoteSaid renders the first line a command said, for the one-line sentence that
// reports it, or nothing when it said nothing.
func quoteSaid(out []byte) string {
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return ": " + line
		}
	}
	return ""
}
