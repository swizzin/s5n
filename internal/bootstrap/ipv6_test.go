package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testIPv6    = "2001:db8::10"
	cniTemplate = `{"ipam":{"type":"host-local"}}`
	cniIPv4     = `{"ranges":[[{"subnet":"10.244.0.0/24"}]]}`
	cniIPv6     = `{"ranges":[[{"subnet":"10.244.0.0/24"}],[{"subnet":"fd5a:5a5a::/117"}]]}`
	unitIPv4    = "[Service]\nExecStart=/usr/local/bin/k0s controller --single \"--kubelet-extra-args=--node-ip=192.0.2.10\"\n"
	nodeIPKey   = "--node-ip="
)

var errKilled = errors.New("killed")

type dualHost struct {
	*hopHost
	unit, config, cni, marker string

	node, up       bool
	nodeV6, podsV6 bool
	addressV6      bool
	brokenDB       bool
	routerStarts   bool
	podsStuck      bool
	staleProxy     bool
	stopped        bool
	servicesV6     bool
	guardV6        bool
	backupV6       bool
	exposed        bool

	calls    int
	failAt   int
	cutAt    int
	cutAfter bool
}

func newDualHost(t *testing.T) *dualHost {
	t.Helper()
	dir := t.TempDir()
	h := &dualHost{
		hopHost: newHopHost(t),
		unit:    filepath.Join(dir, "k0scontroller.service"),
		config:  filepath.Join(dir, "k0s.yaml"),
		cni:     filepath.Join(dir, "10-kuberouter.conflist"),
		marker:  IPv6SetupPath(filepath.Join(dir, "cluster.yaml")),
		node:    true,
		up:      true,
	}
	for path, body := range map[string]string{h.unit: unitIPv4, h.config: k0sNodeConfig("192.0.2.10"), h.cni: cniIPv4} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h *dualHost) engine() K0sIPv6 {
	return K0sIPv6{
		Hop: K0sHop{
			BinPath: h.bin, StateDir: h.state, Backups: h.backups, Run: h, Ready: h,
			Timeout: 3 * time.Second, Interval: time.Second, Now: h.now(), Sleep: func(time.Duration) { h.routerIsUp() },
		},
		Cluster: h, Guard: h, Firewall: h,
		Address6: testIPv6, Marker: h.marker, UnitPath: h.unit, ConfigPath: h.config, CNIConfig: h.cni,
	}
}

func (h *dualHost) now() func() time.Time {
	at := time.Unix(0, 0)
	return func() time.Time { at = at.Add(500 * time.Millisecond); return at }
}

func (h *dualHost) do(change func()) error {
	h.calls++
	if h.calls == h.cutAt && !h.cutAfter {
		panic(errKilled)
	}
	if h.calls == h.failAt {
		return fmt.Errorf("call %d failed", h.calls)
	}
	change()
	h.exposed = h.exposed || h.up && h.podsV6 && !h.guardV6
	if h.calls == h.cutAt {
		panic(errKilled)
	}
	return nil
}

func (h *dualHost) configured() bool {
	config, _ := os.ReadFile(h.config)
	unit, _ := os.ReadFile(h.unit)
	return strings.Contains(string(config), "dualStack") && strings.Contains(string(unit), nodeIPKey+"192.0.2.10,"+testIPv6)
}

func (h *dualHost) touched() bool {
	config, _ := os.ReadFile(h.config)
	unit, _ := os.ReadFile(h.unit)
	return strings.Contains(string(config), "dualStack") || strings.Contains(string(unit), testIPv6)
}

func (h *dualHost) start() {
	if h.up = !h.brokenDB; !h.up {
		return
	}
	h.addressV6 = h.configured()
	if !h.node {
		h.node, h.nodeV6 = true, h.configured()
	}
}

func (h *dualHost) writeCNI() {
	old, _ := os.ReadFile(h.cni)
	body := cniIPv4
	if h.nodeV6 || strings.Contains(string(old), "fd5a") {
		body = cniIPv6
	}
	_ = os.WriteFile(h.cni, []byte(body), 0o644)
}

func (h *dualHost) cniV6() bool {
	data, _ := os.ReadFile(h.cni)
	return strings.Contains(string(data), "fd5a")
}

func (h *dualHost) boot() {
	if h.start(); !h.up {
		return
	}
	h.staleProxy = false
	h.writeCNI()
	h.podsV6 = h.podsV6 || h.cniV6()
	h.exposed = h.exposed || h.podsV6 && !h.guardV6
}

func (h *dualHost) Run(ctx context.Context, path string, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []byte
	var ranErr error
	if args[0] == "restore" {
		h.brokenDB = true
	}
	if args[0] == "backup" && h.Ready(ctx) != nil {
		return []byte("unable to detect cluster status"), errors.New("exit status 1")
	}
	if args[0] == "start" && path != "systemctl" && h.up {
		return []byte("Error: already running"), errors.New("exit status 1")
	}
	err := h.do(func() {
		if path == "systemctl" && args[0] == "stop" && h.brokenDB {
			h.failed = true
		}
		if path != "systemctl" || args[0] == "stop" || args[0] == "reset-failed" {
			out, ranErr = h.hopHost.Run(ctx, path, args...)
		}
		switch args[0] {
		case "backup":
			h.backupV6 = h.nodeV6
		case "restore":
			h.node, h.nodeV6, h.brokenDB, h.staleProxy, h.servicesV6 = true, h.backupV6, false, true, false
		case "stop":
			h.up, h.stopped = false, true
		case "kubectl":
			h.staleProxy = false
		case "start", "restart":
			if ranErr == nil {
				h.start()
			}
		}
	})
	return out, errors.Join(err, ranErr)
}

func (h *dualHost) Ready(context.Context) error {
	if _, err := os.Stat(h.cni); err != nil || !h.up || !h.node {
		return errors.New("not ready")
	}
	return nil
}

func (h *dualHost) NodeIPv6(ctx context.Context) (string, error) {
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case !h.up:
		return "", errors.New("connection refused")
	case h.nodeV6 && h.addressV6:
		return testIPv6, nil
	}
	return "", nil
}

func (h *dualHost) AnyIPv6(context.Context) (bool, error) {
	if !h.up {
		return false, errors.New("connection refused")
	}
	return h.nodeV6 || h.addressV6, nil
}

func (h *dualHost) DeleteNodes(context.Context) error {
	return h.do(func() { h.node, h.nodeV6 = false, false })
}

func (h *dualHost) RestartRouter(context.Context) error {
	return h.do(func() {
		if _, err := os.Stat(h.cni); err != nil {
			_ = os.WriteFile(h.cni, []byte(cniTemplate), 0o644)
		}
		h.routerStarts = true
	})
}

func (h *dualHost) routerIsUp() {
	if h.routerStarts && !h.staleProxy {
		h.routerStarts = false
		h.writeCNI()
	}
}

func (h *dualHost) RestartPods(_ context.Context, withoutIPv6 bool) error {
	return h.do(func() {
		if !withoutIPv6 || !h.podsV6 {
			cni, _ := os.ReadFile(h.cni)
			h.podsV6, h.podsStuck = h.cniV6(), string(cni) == cniTemplate
		}
	})
}

func (h *dualHost) AddIPv6ToServices(context.Context) error {
	if !h.nodeV6 {
		return errors.New("IPv6 is not configured on this cluster")
	}
	return h.do(func() { h.servicesV6 = true })
}

func (h *dualHost) SystemReady(ctx context.Context) (bool, error) { return h.up && h.node, ctx.Err() }

func (h *dualHost) Open(_ context.Context, networks []string) error {
	return h.do(func() { h.guardV6 = slices.Equal(networks, []string{"fd5a:5a5a::/108", "fd5a:5a5a:1::/108"}) })
}

func (h *dualHost) Close(context.Context) error { return h.do(func() { h.guardV6 = false }) }

func (h *dualHost) Running(context.Context) bool { return true }

func (h *dualHost) Trust(context.Context, []string) error { return h.do(func() {}) }

func (h *dualHost) Missing(context.Context, []string) ([]string, error) { return nil, nil }

func (h *dualHost) enable(ctx context.Context) (err error, killed bool) {
	defer func() {
		if r := recover(); r != nil {
			if r != errKilled {
				panic(r)
			}
			killed = true
		}
	}()
	finish, err := h.engine().Enable(ctx)
	if err == nil {
		err = finish()
	}
	return err, false
}

func (h *dualHost) check(t *testing.T, when string, ipv6 bool) {
	t.Helper()
	unit, _ := os.ReadFile(h.unit)
	config, _ := os.ReadFile(h.config)
	wantUnit, wantConfig := unitIPv4, k0sNodeConfig("192.0.2.10")
	if ipv6 {
		wantUnit = strings.Replace(unitIPv4, "192.0.2.10", "192.0.2.10,"+testIPv6, 1)
		wantConfig = k0sDualStackConfig("192.0.2.10")
	}
	if string(unit) != wantUnit || string(config) != wantConfig {
		t.Errorf("%s: unit %q, config %q", when, unit, config)
	}
	if got := []bool{h.nodeV6, h.cniV6(), h.podsV6, h.guardV6, h.servicesV6}; slices.Contains(got, !ipv6) || !h.up || !h.node {
		t.Errorf("%s: node, CNI file, pods, guard, Services on IPv6 = %v, k0s up %v, node %v; want IPv6 %v", when, got, h.up, h.node, ipv6)
	}
	if h.podsStuck {
		t.Errorf("%s: the pods restarted before the router wrote a network for them", when)
	}
	if h.exposed {
		t.Errorf("%s: a pod had an IPv6 address the host guard did not cover", when)
	}
	if got := ReadIPv6Setup(h.marker); got != IPv6SetupNone {
		t.Errorf("%s: the marker says %v", when, got)
	}
}

func TestEnableIPv6(t *testing.T) {
	h := newDualHost(t)
	if err, _ := h.enable(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.check(t, "after a whole run", true)
	calls := h.calls
	t.Run("a power cut at any step", func(t *testing.T) { cutEverywhere(t, calls) })
	t.Run("a failure at any step", func(t *testing.T) { failEverywhere(t, calls) })
	t.Run("a second run that fails goes on, not back", func(t *testing.T) { failTheSecondRun(t, calls) })
}

func cutEverywhere(t *testing.T, calls int) {
	for at := 1; at <= calls; at++ {
		for _, after := range []bool{false, true} {
			when := fmt.Sprintf("cut at call %d (after it: %v)", at, after)
			h := newDualHost(t)
			h.cutAt, h.cutAfter = at, after
			if _, killed := h.enable(t.Context()); !killed {
				t.Fatalf("%s: it was not", when)
			}
			if got := ReadIPv6Setup(h.marker); at > 1 && got != IPv6SetupInterrupted {
				t.Errorf("%s: the marker says %v", when, got)
			}
			h.boot()
			h.cutAt = 0
			if err, _ := h.enable(t.Context()); err != nil {
				t.Fatalf("%s: the second run: %v", when, err)
			}
			h.check(t, when, true)
		}
	}
}

func failEverywhere(t *testing.T, calls int) {
	for at := 2; at < calls; at++ {
		when := fmt.Sprintf("call %d failed", at)
		h := newDualHost(t)
		h.failAt = at
		err, _ := h.enable(t.Context())
		if !errors.Is(err, ErrIPv6Undone) {
			t.Fatalf("%s: %v", when, err)
		}
		h.check(t, when, false)
		if h.stopped != (at > 5) {
			t.Errorf("%s: k0s was stopped: %v", when, h.stopped)
		}
		if err, _ := h.enable(t.Context()); err != nil {
			t.Fatalf("%s: the second run: %v", when, err)
		}
		h.check(t, when+", then again", true)
	}

	h := newDualHost(t)
	h.failAt = calls
	if err, _ := h.enable(t.Context()); err != nil {
		t.Fatalf("the Services were refused once: %v", err)
	}
	h.check(t, "the Services were refused once", true)
}

func failTheSecondRun(t *testing.T, calls int) {
	for cut := 2; cut <= calls; cut++ {
		for step := 2; step <= 2*calls; step++ {
			when := fmt.Sprintf("cut at call %d, then step %d failed", cut, step)
			h := newDualHost(t)
			h.cutAt, h.cutAfter = cut, true
			h.enable(t.Context()) //nolint:errcheck // it was killed
			h.boot()
			touched := h.touched()
			h.cutAt, h.failAt = 0, h.calls+step
			err, _ := h.enable(t.Context())
			if err == nil {
				break
			}
			if undone := errors.Is(err, ErrIPv6Undone); undone == touched {
				t.Fatalf("%s: k0s's files named IPv6: %v, undone: %v (%v)", when, touched, undone, err)
			} else if undone {
				h.check(t, when, false)
			} else if got := ReadIPv6Setup(h.marker); got != IPv6SetupInterrupted {
				t.Fatalf("%s: the marker says %v", when, got)
			}
			if err, _ := h.enable(t.Context()); err != nil {
				t.Fatalf("%s: the third run: %v", when, err)
			}
			h.check(t, when, true)
		}
	}
}

func TestAKilledUndoIsFinished(t *testing.T) {
	whole := newDualHost(t)
	if err, _ := whole.enable(t.Context()); err != nil {
		t.Fatal(err)
	}
	restored := 0
	for fail := 5; fail <= whole.calls; fail++ {
		for cut := fail + 1; ; cut++ {
			h := newDualHost(t)
			h.failAt, h.cutAt = fail, cut
			if _, killed := h.enable(t.Context()); !killed {
				break
			}
			if h.brokenDB {
				restored++
			}
			finishTheUndo(t, h, fmt.Sprintf("call %d failed, cut at call %d", fail, cut))

			h = newDualHost(t)
			h.failAt, h.cutAt = fail, cut
			h.enable(t.Context()) //nolint:errcheck // it was killed
			h.boot()
			finishTheUndo(t, h, fmt.Sprintf("call %d failed, cut at call %d, then a reboot", fail, cut))

			for step := 2; step <= whole.calls; step++ {
				h = newDualHost(t)
				h.failAt, h.cutAt = fail, cut
				h.enable(t.Context()) //nolint:errcheck // it was killed
				h.boot()
				failOnceMore(t, h, step, fmt.Sprintf("call %d failed, cut at call %d, a reboot, then step %d failed", fail, cut, step))
			}
		}
	}
	if restored == 0 {
		t.Error("no cut landed in the restore")
	}
}

func failOnceMore(t *testing.T, h *dualHost, step int, when string) {
	t.Helper()
	h.cutAt, h.failAt = 0, h.calls+step
	if err, _ := h.enable(t.Context()); errors.Is(err, ErrIPv6Undone) {
		h.check(t, when, false)
	}
	finishTheUndo(t, h, when)
}

func finishTheUndo(t *testing.T, h *dualHost, when string) {
	t.Helper()
	h.failAt, h.cutAt = 0, 0
	err, _ := h.enable(t.Context())
	if err != nil {
		t.Fatalf("%s: the next run: %v", when, err)
	}
	h.check(t, when, true)
}

func TestAK0sThatDoesNotAnswerIsLeftAlone(t *testing.T) {
	for name, change := range map[string]func(h *dualHost){
		"it does not start": func(h *dualHost) { h.failAt = 1 },
		"no API":            func(h *dualHost) { h.brokenDB = true },
	} {
		t.Run(name, func(t *testing.T) {
			h := newDualHost(t)
			change(h)
			if err, _ := h.enable(t.Context()); err == nil || errors.Is(err, ErrIPv6Undone) {
				t.Fatalf("got %v", err)
			}
			if h.calls != 1 || h.touched() || ReadIPv6Setup(h.marker) != IPv6SetupNone {
				t.Errorf("it changed the host: %d calls", h.calls)
			}
		})
	}
}

func TestAnUndoThatFailsKeepsTheMarker(t *testing.T) {
	h := newDualHost(t)
	h.staysUp = true
	h.failAt = 6
	err, _ := h.enable(t.Context())
	if err == nil || errors.Is(err, ErrIPv6Undone) {
		t.Fatalf("got %v, want a failure that is not undone", err)
	}
	if got := ReadIPv6Setup(h.marker); got != IPv6SetupInterrupted {
		t.Fatalf("the marker says %v", got)
	}
}

func TestCtrlCGoesBackToIPv4(t *testing.T) {
	h := newDualHost(t)
	ctx, cancel := context.WithCancel(t.Context())
	engine := h.engine()
	engine.Cluster = cancelling{h, cancel}
	if _, err := engine.Enable(ctx); !errors.Is(err, ErrIPv6Undone) || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	h.check(t, "after Ctrl-C", false)
}

type cancelling struct {
	*dualHost
	cancel context.CancelFunc
}

func (c cancelling) DeleteNodes(ctx context.Context) error {
	defer c.cancel()
	return c.dualHost.DeleteNodes(ctx)
}

func TestCtrlCBeforeTheNodeIsDeletedLeavesK0sRunning(t *testing.T) {
	h := newDualHost(t)
	ctx, cancel := context.WithCancel(t.Context())
	engine := h.engine()
	engine.Cluster = cancellingRead{h, cancel}
	if _, err := engine.Enable(ctx); !errors.Is(err, ErrIPv6Undone) || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	h.check(t, "after Ctrl-C", false)
	if h.stopped {
		t.Errorf("k0s was stopped: %q", h.trace)
	}
}

type cancellingRead struct {
	*dualHost
	cancel context.CancelFunc
}

func (c cancellingRead) NodeIPv6(ctx context.Context) (string, error) {
	defer c.cancel()
	return c.dualHost.NodeIPv6(ctx)
}

func TestEnableIPv6LeavesFilesItDidNotWrite(t *testing.T) {
	for name, edit := range map[string]func(h *dualHost) (path, body string){
		"config":     func(h *dualHost) (string, string) { return h.config, k0sNodeConfig("192.0.2.10") + "    calico: {}\n" },
		"no node-ip": func(h *dualHost) (string, string) { return h.unit, "[Service]\nExecStart=k0s controller\n" },
		"other node-ip": func(h *dualHost) (string, string) {
			return h.unit, strings.Replace(unitIPv4, "192.0.2.10", "192.0.2.99", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newDualHost(t)
			path, body := edit(h)
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			err, _ := h.enable(t.Context())
			if err == nil || !strings.Contains(err.Error(), "has been edited") {
				t.Fatalf("got %v", err)
			}
			if h.calls != 0 || ReadIPv6Setup(h.marker) != IPv6SetupNone {
				t.Fatalf("it made %d changes first", h.calls)
			}
		})
	}
}

func TestIPv6SetupTellsRunningFromInterrupted(t *testing.T) {
	path := IPv6SetupPath(filepath.Join(t.TempDir(), "cluster.yaml"))
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := markIPv6Setup(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("a user can't read the marker: %v, %v", info.Mode(), err)
	}
	if got := ReadIPv6Setup(path); got != IPv6SetupRunning {
		t.Errorf("while it runs the marker says %v", got)
	}
	m.leave()
	if got := ReadIPv6Setup(path); got != IPv6SetupInterrupted {
		t.Errorf("after it was killed the marker says %v", got)
	}
}
