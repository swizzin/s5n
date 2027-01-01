package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

// K0sBackupsDir is where a hop keeps its archives, root's own 0700. Under /var/lib
// because an archive holds the cluster's CA keys and its database, which is state and not
// configuration (internal/authelia/manifests.go:63 keeps the login's state beside it).
const K0sBackupsDir = "/var/lib/s5n/k0s-backups"

// k0sBackupsKept is how many archives a hop leaves: the one it made and the one before
// it, so a bad restore still has an archive to go back to.
const k0sBackupsKept = 2

// K0sHopResult is what a hop did: the version it found, the one it left, and whether it
// had to put the first back.
type K0sHopResult struct {
	Changed bool
	From    string
	To      string
	// Backup is the archive this hop made. A hop that changed nothing makes none.
	Backup string
	// Restored is a hop that failed and is back on From.
	Restored       bool
	RollbackFailed bool
}

// K0sHop moves the k0s on this host to the release a chart pins, in place: the
// installer's verified download, one backup, stop, swap, start, the installer's waits.
// A hop that cannot come up puts the old binary back, and a minor hop also restores the
// archive.
//
// It needs no `k0s install --force`: the unit k0s wrote runs the path /usr/local/bin/k0s
// with the same arguments at every version (pkg/install/systemd_linux.go:18 at
// v1.37.2+k0s.1), and `--force` uninstalls the unit before installing it again
// (pkg/install/service.go:90-117), which would take the controller down for a reason
// unrelated to the version.
type K0sHop struct {
	// BinPath, StateDir and ConfPath are the binary, k0s's state and the admin
	// kubeconfig. Empty means the constants.
	BinPath, StateDir, ConfPath string
	// Backups is where k0s writes its archive; empty means K0sBackupsDir.
	Backups string
	// ReleaseBase is where k0s's assets are served; empty is its own release page.
	ReleaseBase string
	Fetch       Downloader
	Run         Runner
	Ready       Readiness
	// Kubelets reads the node's kubelet version, which must be the binary's before box
	// moves it. Nil reads it through Ready or the admin kubeconfig.
	Kubelets Kubelet
	Say      say.Reporter
	// Timeout and Interval bound the readiness wait; zero means the installer's.
	Timeout, Interval time.Duration
	Now               func() time.Time
	Sleep             func(time.Duration)
}

// Kubelet answers the one question the cross-check asks: which Kubernetes version the
// node is running.
type Kubelet interface {
	KubeletVersion(ctx context.Context) (string, error)
}

// K0sRunningVersion is what the k0s binary on this host says it is: `box update --check`
// reads it to say which move it would plan, and a hop reads it before it writes.
func K0sRunningVersion(ctx context.Context) (string, error) { return K0sHop{}.version(ctx) }

// Hop makes the move. Every refusal that changes nothing happens before the backup, and
// every failure after it ends with the old version running.
func (h K0sHop) Hop(ctx context.Context, pins release.Versions) (K0sHopResult, error) {
	var res K0sHopResult
	rel, err := k0sReleaseFor(pins, runtime.GOARCH)
	if err != nil {
		return res, err
	}
	rel.Base = h.ReleaseBase
	from, err := h.version(ctx)
	if err != nil {
		return res, err
	}
	res.From = from
	running, err := release.ParseK0sVersion(from)
	if err != nil {
		return res, fmt.Errorf("%s version: %w", h.binPath(), err)
	}
	pinned, err := release.ParseK0sVersion(rel.Version)
	if err != nil {
		return res, err
	}
	if pinned.Same(running) {
		return res, nil
	}
	if !pinned.Newer(running) {
		// A pin behind what runs is someone's hand upgrade: nothing to move, and box
		// never moves k0s backwards. The hop that failed is the only step back.
		h.report().Detail(fmt.Sprintf("this host runs k0s %s, which is newer than %s: box leaves it", from, rel.Version))
		return res, nil
	}
	if err := h.crossCheck(ctx, running); err != nil {
		return res, err
	}
	want, err := h.nodeIPs(ctx)
	if err != nil {
		return res, err
	}

	backup, err := h.backup(ctx)
	if err != nil {
		// Nothing has changed yet: the controller is up and the binary is the old one.
		return res, fmt.Errorf("no k0s backup, so box did not move k0s: %w", err)
	}
	res.Backup = backup
	h.report().Detail("k0s backup " + backup)

	staged := h.binPath() + ".hop"
	if err := h.installer().writeBinary(ctx, rel, staged); err != nil {
		_ = os.Remove(staged) //nolint:forbidigo // /usr/local/bin is root's 0755, and the staged k0s lands there
		return res, err
	}
	if moved, err := h.swap(ctx, staged, rel.Version, want); err != nil {
		restore := ""
		if moved && running.Minor() < pinned.Minor() {
			// A minor's API server may have migrated what kine holds, so the old binary
			// only starts against the archive; a patch shares the schema.
			restore = backup
		}
		if backErr := h.putBack(context.WithoutCancel(ctx), staged, from, restore, moved, want); backErr != nil {
			res.RollbackFailed = true
			return res, fmt.Errorf("k0s %s did not come up (%v), and %s did not come back either: %v", rel.Version, err, from, backErr)
		}
		res.Restored = true
		err = fmt.Errorf("k0s %s did not come up (%v); box is back on %s", rel.Version, err, from)
		if restore != "" {
			err = errors.Join(err, h.restartWatchers(context.WithoutCancel(ctx)))
		}
		return res, err
	}
	res.Changed, res.To = true, rel.Version
	return res, nil
}

// swap is the move itself: the controller stops, the old binary becomes k0s.previous,
// the staged one takes its path, and systemd starts the unit that names that path.
func (h K0sHop) swap(ctx context.Context, staged, to string, want []string) (moved bool, err error) {
	if err := h.stop(ctx); err != nil {
		return false, err
	}
	if err := os.Rename(h.binPath(), h.previousPath()); err != nil { //nolint:forbidigo // /usr/local/bin is root's 0755, and the k0s binary lands there
		return false, fmt.Errorf("keep %s as %s: %w", h.binPath(), h.previousPath(), err)
	}
	if err := os.Rename(staged, h.binPath()); err != nil { //nolint:forbidigo // /usr/local/bin is root's 0755, and the k0s binary lands there
		return true, fmt.Errorf("put k0s %s at %s: %w", to, h.binPath(), err)
	}
	if err := h.start(ctx); err != nil {
		return true, err
	}
	if err := h.waitReady(ctx); err != nil {
		return true, err
	}
	if err := h.checkNodeIPs(ctx, want); err != nil {
		return true, err
	}
	// The binary's own answer is the proof the hop moved it: systemd restarted a unit
	// whose path did not change.
	got, err := h.version(ctx)
	if err != nil {
		return true, err
	}
	if got != to {
		return true, fmt.Errorf("%s reports k0s %s, not %s", h.binPath(), got, to)
	}
	return true, nil
}

// putBack is the rollback: k0s down, the previous binary at its path, the archive
// restored when the hop crossed a minor, k0s up, and the version it reports checked
// against the one it should be.
func (h K0sHop) putBack(ctx context.Context, staged, from, archive string, moved bool, want []string) error {
	if out, err := h.runner()(ctx, "systemctl", "stop", k0sControllerUnit); err != nil {
		return fmt.Errorf("systemctl stop %s: %v%s", k0sControllerUnit, err, quoteSaid(out))
	}
	if moved {
		if err := os.Rename(h.previousPath(), h.binPath()); err != nil { //nolint:forbidigo // /usr/local/bin is root's 0755, and the k0s binary lands there
			return fmt.Errorf("put %s back at %s: %w", from, h.binPath(), err)
		}
	}
	_ = os.Remove(staged) //nolint:forbidigo // /usr/local/bin is root's 0755, and the staged k0s lands there
	if archive != "" {
		if err := h.restore(ctx, archive); err != nil {
			return err
		}
	}
	if err := h.start(ctx); err != nil {
		return err
	}
	if err := h.waitReady(ctx); err != nil {
		return err
	}
	back, err := h.version(ctx)
	if err != nil {
		return err
	}
	if back != from {
		// systemd's start of a unit that never stopped is a no-op, so the proof this
		// worked is the binary's own answer.
		return fmt.Errorf("%s reports k0s %s, not %s", h.binPath(), back, from)
	}
	return h.checkNodeIPs(ctx, want)
}

// restore recovers k0s's state from the archive. `k0s restore` refuses to run while the
// controller is up (cmd/restore/restore_unix.go:70-73 at v1.37.2+k0s.1), and writes the
// k0s.yaml it recovered into the working directory unless --config-out names a path
// (:60, :95-105), so box names one under its backups.
func (h K0sHop) restore(ctx context.Context, archive string) error {
	dir := h.installer().stateDir()
	_, missing := os.Stat(filepath.Join(dir, k0sDatabase))
	if err := clearK0sState(dir); err != nil {
		return fmt.Errorf("clear what the new k0s wrote: %w", err)
	}
	out, err := h.runner()(ctx, h.binPath(), "restore", archive, "--config-out", strings.TrimSuffix(archive, ".tar.gz")+"-restored.yaml")
	if err != nil {
		return fmt.Errorf("k0s restore %s: %v%s", archive, err, quoteSaid(out))
	}
	if missing != nil {
		return nil
	}
	return k0sDatabaseRestored(dir, archive)
}

// An API server takes its address out of the kubernetes Service when it stops. The backup is from before that, so
// kube-proxy sees no change after a restore and goes on refusing the Service. Other watchers miss changes the same way.
// https://github.com/kubernetes/kubernetes/blob/v1.37.4/pkg/controlplane/controller/kubernetesservice/controller.go#L130
func (h K0sHop) restartWatchers(ctx context.Context) error {
	errs := []error{
		h.RestartKubeProxy(ctx),
		h.restartPods(ctx, "rollout", "restart", "-n", "kube-system", "deployment/coredns"),
	}
	for _, pods := range [][]string{
		{"kube-system", "-l", "k8s-app=kube-router"},
		{"metallb-system", "--all"},
		{string(ComponentCertManager), "--all"},
		{"envoy-gateway-system", "-l", "!gateway.envoyproxy.io/owning-gateway-name,!gateway.envoyproxy.io/owning-gatewayclass"},
	} {
		errs = append(errs, h.deletePods(ctx, "--wait=false", pods...))
	}
	return errors.Join(errs...)
}

func (h K0sHop) RestartKubeProxy(ctx context.Context) error {
	return h.deletePods(ctx, "--timeout=60s", "kube-system", "-l", "k8s-app=kube-proxy")
}

func (h K0sHop) deletePods(ctx context.Context, wait string, pods ...string) error {
	return h.restartPods(ctx, append([]string{"delete", "pod", wait, "-n"}, pods...)...)
}

const restartPodsTimeout = 90 * time.Second

func (h K0sHop) restartPods(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, restartPodsTimeout)
	defer cancel()
	if out, err := h.runner()(ctx, h.binPath(), append([]string{"kubectl", "--kubeconfig", h.confPath()}, args...)...); err != nil {
		return fmt.Errorf("couldn't restart pods: %v%s", err, quoteSaid(out))
	}
	return nil
}

// backup makes the archive a rollback needs, and leaves the last k0sBackupsKept: a
// restore is only as good as the archive it reads. For a single-node controller on kine
// and SQLite it holds the database (VACUUM INTO, internal/backup/sqlitedb_unix.go:40 at
// v1.37.2+k0s.1), the certificates, manifests, OCI bundle, Helm home and k0s.yaml
// (internal/backup/manager_unix.go:77-102), which is every file the controller reads.
func (h K0sHop) backup(ctx context.Context) (string, error) {
	dir := h.backupsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:forbidigo // box's own state directory, root's
		return "", fmt.Errorf("create %s: %w", dir, err)
	}
	// 0700 even when something else made the directory first: the archive is the
	// cluster's keys and its database.
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:forbidigo // box's own state directory, root's
		return "", fmt.Errorf("make %s root's 0700: %w", dir, err)
	}
	out, err := h.runner()(ctx, h.binPath(), "backup", "--save-path", dir)
	if err != nil {
		return "", fmt.Errorf("k0s backup --save-path %s: %v%s", dir, err, quoteSaid(out))
	}
	kept, err := trimBackups(dir)
	if err != nil {
		return "", err
	}
	if len(kept) == 0 {
		// k0s printed success and left nothing: a hop with no way back.
		return "", fmt.Errorf("k0s backup wrote no archive to %s", dir)
	}
	made := kept[len(kept)-1]
	if err := nameK0sStorage(made); err != nil {
		return "", err
	}
	return made, nil
}

// trimBackups leaves the newest archives and returns them oldest first. k0s names each
// file with the instant it was taken (`k0s_backup_<timestamp>.tar.gz`,
// internal/backup/util_unix.go:21 at v1.37.2+k0s.1), so the name sorts as the time.
func trimBackups(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "k0s_backup_") || !strings.HasSuffix(e.Name(), ".tar.gz") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for len(names) > k0sBackupsKept {
		oldest := filepath.Join(dir, names[0])
		if err := os.Remove(oldest); err != nil { //nolint:forbidigo // box's own directory under /etc/s5n, root's 0755
			return nil, fmt.Errorf("remove %s: %w", oldest, err)
		}
		names = names[1:]
	}
	for i, name := range names {
		names[i] = filepath.Join(dir, name)
	}
	return names, nil
}

// crossCheck refuses the hop when the binary and the node disagree: someone moved one of
// them by hand, and box cannot say which version the next start would run.
func (h K0sHop) crossCheck(ctx context.Context, running release.K0sVersion) error {
	kubelets := h.kubelets()
	if kubelets == nil {
		return nil
	}
	node, err := kubelets.KubeletVersion(ctx)
	if err != nil {
		return fmt.Errorf("read the kubelet version: %w", err)
	}
	parsed, err := release.ParseK0sVersion(node)
	if err != nil {
		return fmt.Errorf("the node reports kubelet %q: %w", node, err)
	}
	// A k0s node reports the first build as +k0s and the respins as +k0s.n, so the
	// respin is not the comparison; the Kubernetes version is.
	if !parsed.Version.Equal(running.Version) {
		return fmt.Errorf("this host runs k0s %s but its node runs kubelet %s: something moved one of them by hand, and box will not hop over the difference", running, node)
	}
	return nil
}

// nodeIPs is the address the node registered before the hop: the hop must come back on
// it, because every pod's MTU follows the interface behind it.
func (h K0sHop) nodeIPs(ctx context.Context) ([]string, error) {
	ips, err := h.ready().NodeIPs(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the address the node registered: %w", err)
	}
	return ips, nil
}

// checkNodeIPs is the same question after the start, with the answers the hop began with.
func (h K0sHop) checkNodeIPs(ctx context.Context, want []string) error {
	if len(want) == 0 {
		return nil
	}
	got, err := h.nodeIPs(ctx)
	if err != nil {
		return err
	}
	for _, ip := range want {
		if !containsString(got, ip) {
			return fmt.Errorf("the node registered %s, not %s, the address it had before the hop: every pod would take the MTU of the interface behind that address", strings.Join(got, ", "), ip)
		}
	}
	return nil
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// version is what the binary at the path says it is, which is the only answer that
// outlives a rollback.
func (h K0sHop) version(ctx context.Context) (string, error) {
	out, err := h.runner()(ctx, h.binPath(), "version")
	if err != nil {
		return "", fmt.Errorf("%s version: %v%s", h.binPath(), err, quoteSaid(out))
	}
	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	if line == "" {
		return "", fmt.Errorf("%s version printed nothing", h.binPath())
	}
	return line, nil
}

// stop stops the unit; a controller that is already stopped is what the caller wanted.
func (h K0sHop) stop(ctx context.Context) error {
	out, err := h.runner()(ctx, h.binPath(), "stop")
	if err == nil {
		return nil
	}
	if strings.Contains(string(out), "already stopped") {
		return nil
	}
	return fmt.Errorf("k0s stop: %v%s", err, quoteSaid(out))
}

// start starts the unit k0s installed, which names the binary's path, not its version.
func (h K0sHop) start(ctx context.Context) error {
	// k0s start refuses a unit systemd calls failed, which it is after a k0s that exits with an error when stopped:
	// https://github.com/kardianos/service/blob/v1.2.4/service_systemd_linux.go#L267
	_, _ = h.runner()(ctx, "systemctl", "reset-failed", k0sControllerUnit)
	out, err := h.runner()(ctx, h.binPath(), "start")
	if err != nil {
		return fmt.Errorf("k0s start: %v%s", err, quoteSaid(out))
	}
	return nil
}

// installer is the download and the readiness wait the hop shares with bootstrap's: one
// sequence, one set of budgets.
func (h K0sHop) installer() K0sInstaller {
	return K0sInstaller{
		Say:         h.Say,
		Fetch:       h.Fetch,
		Run:         h.Run,
		Ready:       h.Ready,
		BinPath:     h.BinPath,
		StateDir:    h.StateDir,
		ReleaseBase: h.ReleaseBase,
		ConfPath:    h.ConfPath,
		Timeout:     h.Timeout,
		Interval:    h.Interval,
		Now:         h.Now,
		Sleep:       h.Sleep,
	}
}

func (h K0sHop) waitReady(ctx context.Context) error {
	return h.installer().waitReady(ctx)
}

func (h K0sHop) report() say.Reporter { return say.Or(h.Say, nil) }

func (h K0sHop) runner() func(context.Context, string, ...string) ([]byte, error) {
	if h.Run != nil {
		return h.Run.Run
	}
	return ExecRunner{}.Run
}

func (h K0sHop) ready() Readiness {
	if h.Ready != nil {
		return h.Ready
	}
	return APIReadiness{ConfigPath: h.confPath()}
}

// kubelets is the cross-check's reader: the caller's, the readiness check's own when it
// can answer, or the admin kubeconfig.
func (h K0sHop) kubelets() Kubelet {
	if h.Kubelets != nil {
		return h.Kubelets
	}
	if ready, ok := h.ready().(Kubelet); ok {
		return ready
	}
	return APIReadiness{ConfigPath: h.confPath()}
}

func (h K0sHop) binPath() string {
	if h.BinPath != "" {
		return h.BinPath
	}
	return K0sBinaryPath
}

// previousPath is where the binary a hop replaced is kept: beside the one that runs, so
// the rollback is a rename.
func (h K0sHop) previousPath() string { return h.binPath() + ".previous" }

func (h K0sHop) confPath() string {
	if h.ConfPath != "" {
		return h.ConfPath
	}
	return K0sAdminConfig
}

// backupsDir is this hop's directory, or box's own.
func (h K0sHop) backupsDir() string {
	if h.Backups != "" {
		return h.Backups
	}
	return K0sBackupsDir
}
