package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/wait"
)

type IPv6Cluster interface {
	NodeIPv6(ctx context.Context) (string, error)
	AnyIPv6(ctx context.Context) (bool, error)
	DeleteNodes(ctx context.Context) error
	RestartRouter(ctx context.Context) error
	RestartPods(ctx context.Context, withoutIPv6 bool) error
	SystemReady(ctx context.Context) (bool, error)
	AddIPv6ToServices(ctx context.Context) error
}

type IPv6Guard interface {
	Open(ctx context.Context, networks []string) error
	Close(ctx context.Context) error
}

var ErrIPv6Undone = errors.New("rolled back to IPv4 only")

func IPv6Networks() []string { return []string{k0sPodCIDR6, k0sServiceCIDR6} }

type K0sIPv6 struct {
	Hop                             K0sHop
	Cluster                         IPv6Cluster
	Guard                           IPv6Guard
	Firewall                        Firewall
	Address6                        string
	Marker                          string
	UnitPath, ConfigPath, CNIConfig string
}

type K0sIPv6State struct {
	Address   string
	Converted bool

	unit    []byte
	touched bool
}

var unitNodeIP = regexp.MustCompile(`--node-ip=[^\s"']+`)

func (c K0sIPv6) Look() (K0sIPv6State, error) {
	var s K0sIPv6State
	config, err := os.ReadFile(c.configPath())
	if err != nil {
		return s, err
	}
	if _, outcome := k0sConfigMetrics(config); outcome == k0sConfigEdited {
		return s, fmt.Errorf("%s has been edited, so box can't change it", c.configPath())
	}
	values, err := k0sConfigValues(config)
	if err != nil {
		return s, err
	}
	s.Address = values["spec.api.address"]
	dual := string(config) == k0sDualStackConfig(s.Address)
	if s.unit, err = os.ReadFile(c.unitPath()); err != nil {
		return s, err
	}
	pinned := unitNodeIP.FindAll(s.unit, -1)
	if len(pinned) != 1 {
		return s, fmt.Errorf("%s has been edited, so box can't change it", c.unitPath())
	}
	v4, v6, _ := strings.Cut(strings.TrimPrefix(string(pinned[0]), "--node-ip="), ",")
	if v4 != s.Address {
		return s, fmt.Errorf("%s has been edited, so box can't change it", c.unitPath())
	}
	s.Converted, s.touched = dual && v6 != "", dual || v6 != ""
	return s, nil
}

func (c K0sIPv6) Enable(ctx context.Context) (finish func() error, err error) {
	state, err := c.Look()
	if err != nil {
		return nil, err
	}
	halfRestored := ipv6SetupArchive(c.Marker)
	ipv6, startErr := c.started(ctx)
	if startErr != nil && (halfRestored == "" || ctx.Err() != nil) {
		return nil, startErr
	}
	marker, err := markIPv6Setup(c.Marker)
	if err != nil {
		return nil, err
	}
	defer func() {
		if finish == nil {
			marker.leave()
		}
	}()
	if err := c.finishUndo(context.WithoutCancel(ctx), state, marker, halfRestored, ipv6, startErr); err != nil {
		return nil, err
	}
	if err := errors.Join(ctx.Err(), marker.write("")); err != nil {
		return nil, err
	}
	if state.touched || ipv6 {
		err = c.goOn(ctx, state)
	} else {
		err = c.convertOrUndo(ctx, state, marker)
	}
	if err != nil {
		return nil, err
	}
	return marker.remove, nil
}

func (c K0sIPv6) finishUndo(ctx context.Context, state K0sIPv6State, marker *ipv6Marker, archive string, ipv6 bool, startErr error) error {
	if startErr != nil {
		if err := c.undo(ctx, state, archive, marker); err != nil {
			return errors.Join(startErr, err)
		}
		return nil
	}
	if archive != "" && !ipv6 {
		return c.settle(ctx)
	}
	return nil
}

func (c K0sIPv6) goOn(ctx context.Context, state K0sIPv6State) error {
	if err := c.openGuard(ctx); err != nil {
		return err
	}
	if err := c.setFiles(ctx, state); err != nil {
		return err
	}
	return c.convert(ctx, new(bool))
}

func (c K0sIPv6) convertOrUndo(ctx context.Context, state K0sIPv6State, marker *ipv6Marker) error {
	archive, err := c.Hop.backup(ctx)
	if err == nil {
		c.Hop.report().Detail("k0s backup " + archive)
		err = c.openGuard(ctx)
	}
	whole := context.WithoutCancel(ctx)
	if err != nil {
		if closeErr := c.Guard.Close(whole); closeErr != nil {
			return errors.Join(err, closeErr)
		}
		return errors.Join(err, ErrIPv6Undone, marker.remove())
	}
	k0sChanged := false
	if err = c.setFiles(ctx, state); err == nil {
		err = c.convert(ctx, &k0sChanged)
	}
	if err == nil {
		return nil
	}
	c.Hop.report().Detail("rolling back to IPv4 only: " + err.Error())
	var undoErr error
	if k0sChanged {
		undoErr = c.undo(whole, state, archive, marker)
	} else {
		undoErr = c.unsetFiles(whole, state)
	}
	if undoErr != nil {
		return fmt.Errorf("%w. Rollback failed: %w", err, undoErr)
	}
	return errors.Join(err, ErrIPv6Undone, marker.remove())
}

func (c K0sIPv6) openGuard(ctx context.Context) error {
	if err := c.Guard.Open(ctx, IPv6Networks()); err != nil {
		return fmt.Errorf("couldn't update the host guard: %w", err)
	}
	if c.Firewall.Running(ctx) {
		return c.Firewall.Trust(ctx, IPv6Networks())
	}
	return nil
}

func (c K0sIPv6) setFiles(ctx context.Context, state K0sIPv6State) error {
	return c.writeFiles(ctx, state, k0sDualStackConfig(state.Address), state.Address+","+c.Address6)
}

func (c K0sIPv6) unsetFiles(ctx context.Context, state K0sIPv6State) error {
	if err := c.writeFiles(ctx, state, k0sNodeConfig(state.Address), state.Address); err != nil {
		return err
	}
	return c.Guard.Close(ctx)
}

func (c K0sIPv6) convert(ctx context.Context, k0sChanged *bool) error {
	if err := c.registerNode(ctx, k0sChanged); err != nil {
		return err
	}
	if !c.cniHasIPv6() {
		if err := c.Cluster.RestartRouter(ctx); err != nil {
			return fmt.Errorf("couldn't restart kube-router: %w", err)
		}
		if err := c.until(ctx, "kube-router", func(context.Context) (bool, error) {
			return c.cniHasIPv6(), nil
		}); err != nil {
			return err
		}
	}
	if err := c.systemReady(ctx); err != nil {
		return err
	}
	if err := c.Cluster.RestartPods(ctx, true); err != nil {
		return fmt.Errorf("couldn't restart pods: %w", err)
	}
	if err := c.systemReady(ctx); err != nil {
		return err
	}
	return c.until(ctx, "the Kubernetes API", func(ctx context.Context) (bool, error) {
		err := c.Cluster.AddIPv6ToServices(ctx)
		return err == nil, err
	})
}

// The API refuses a new pod network for a Node that has one, so the Node registers again:
// https://github.com/kubernetes/kubernetes/blob/v1.37.4/pkg/apis/core/validation/validation.go#L7692
func (c K0sIPv6) registerNode(ctx context.Context, k0sChanged *bool) error {
	node, err := c.nodeIPv6(ctx)
	if err != nil {
		return err
	}
	if node == c.Address6 {
		return c.k0sReady(ctx)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	whole := context.WithoutCancel(ctx)
	*k0sChanged = true
	if err := c.Cluster.DeleteNodes(whole); err != nil {
		return fmt.Errorf("couldn't delete the node: %w", err)
	}
	if err := c.systemctl(whole, "restart", k0sControllerUnit); err != nil {
		return err
	}
	if err := c.k0sReady(ctx); err != nil {
		return err
	}
	return c.until(ctx, "the node to register "+c.Address6, func(ctx context.Context) (bool, error) {
		node, err := c.Cluster.NodeIPv6(ctx)
		return node == c.Address6, err
	})
}

func (c K0sIPv6) undo(ctx context.Context, state K0sIPv6State, archive string, marker *ipv6Marker) error {
	if err := c.systemctl(ctx, "stop", k0sControllerUnit); err != nil {
		return err
	}
	if err := c.writeFiles(ctx, state, k0sNodeConfig(state.Address), state.Address); err != nil {
		return err
	}
	if err := os.Remove(c.cniConfig()); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:forbidigo // k0s's own file under /etc/cni/net.d, which is root's
		return err
	}
	if err := marker.write(archive); err != nil {
		return err
	}
	if err := c.Hop.restore(ctx, archive); err != nil {
		return err
	}
	if err := c.Hop.start(ctx); err != nil {
		return err
	}
	return c.settle(ctx)
}

func (c K0sIPv6) settle(ctx context.Context) error {
	if _, err := c.nodeIPv6(ctx); err != nil {
		return err
	}
	if err := c.Hop.RestartKubeProxy(ctx); err != nil {
		return err
	}
	if err := c.Cluster.RestartRouter(ctx); err != nil {
		return fmt.Errorf("couldn't restart kube-router: %w", err)
	}
	if err := c.until(ctx, "kube-router", func(context.Context) (bool, error) {
		return c.cniHasIPv4() && !c.cniHasIPv6(), nil
	}); err != nil {
		return err
	}
	if err := c.k0sReady(ctx); err != nil {
		return err
	}
	if err := c.Cluster.RestartPods(ctx, false); err != nil {
		return fmt.Errorf("couldn't restart pods: %w", err)
	}
	if err := c.systemReady(ctx); err != nil {
		return err
	}
	return c.Guard.Close(ctx)
}

func (c K0sIPv6) writeFiles(ctx context.Context, state K0sIPv6State, config, nodeIP string) error {
	unit := unitNodeIP.ReplaceAllLiteral(state.unit, []byte("--node-ip="+nodeIP))
	if err := atomicfile.Write(c.configPath(), []byte(config), 0o644); err != nil {
		return err
	}
	if err := atomicfile.Write(c.unitPath(), unit, 0o644); err != nil {
		return err
	}
	return c.systemctl(ctx, "daemon-reload")
}

func (c K0sIPv6) systemctl(ctx context.Context, args ...string) error {
	if out, err := c.Hop.runner()(ctx, "systemctl", args...); err != nil {
		return fmt.Errorf("systemctl %s: %v%s", strings.Join(args, " "), err, quoteSaid(out))
	}
	return nil
}

var cniIPv4Subnet = regexp.MustCompile(`"subnet"\s*:\s*"\d+\.`)

func (c K0sIPv6) cniHasIPv4() bool {
	data, err := os.ReadFile(c.cniConfig())
	return err == nil && cniIPv4Subnet.Match(data)
}

func (c K0sIPv6) cniHasIPv6() bool {
	data, err := os.ReadFile(c.cniConfig())
	network := netip.MustParsePrefix(k0sPodCIDR6).Addr().String()
	return err == nil && strings.Contains(string(data), strings.TrimSuffix(network, ":"))
}

func (c K0sIPv6) nodeIPv6(ctx context.Context) (string, error) {
	var node string
	var last error
	err := c.until(ctx, "the Kubernetes API", func(ctx context.Context) (bool, error) {
		node, last = c.Cluster.NodeIPv6(ctx)
		return last == nil, last
	})
	return node, err
}

func (c K0sIPv6) started(ctx context.Context) (ipv6 bool, err error) {
	if err := c.systemctl(ctx, "start", k0sControllerUnit); err != nil {
		return false, err
	}
	var last error
	err = c.until(ctx, "the Kubernetes API", func(ctx context.Context) (bool, error) {
		ipv6, last = c.Cluster.AnyIPv6(ctx)
		return last == nil, last
	})
	return ipv6, err
}

func (c K0sIPv6) k0sReady(ctx context.Context) error {
	if err := c.Hop.waitReady(ctx); err != nil {
		return fmt.Errorf("k0s %w", err)
	}
	return nil
}

func (c K0sIPv6) systemReady(ctx context.Context) error {
	return c.until(ctx, "kube-system pods", c.Cluster.SystemReady)
}

func (c K0sIPv6) until(ctx context.Context, what string, done func(context.Context) (bool, error)) error {
	timeout, interval := c.Hop.installer().bounds()
	var last error
	waited, err := wait.UntilClock(ctx, wait.Clock{Now: c.Hop.Now, Sleep: c.Hop.Sleep}, timeout, interval,
		func(ctx context.Context) (bool, error) {
			var ok bool
			ok, last = done(ctx)
			return ok && last == nil, nil
		})
	switch {
	case err != nil:
		return err
	case waited.Done:
		return nil
	case last != nil:
		return fmt.Errorf("timed out waiting for %s: %w", what, last)
	}
	return fmt.Errorf("timed out waiting for %s", what)
}

func (c K0sIPv6) unitPath() string {
	if c.UnitPath != "" {
		return c.UnitPath
	}
	return K0sUnitPath
}

func (c K0sIPv6) configPath() string {
	if c.ConfigPath != "" {
		return c.ConfigPath
	}
	return K0sConfigPath
}

func (c K0sIPv6) cniConfig() string {
	if c.CNIConfig != "" {
		return c.CNIConfig
	}
	return filepath.Join(CNIDir, kubeRouterCNIConfig)
}
