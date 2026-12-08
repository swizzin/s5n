package setup

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// A node port is a port on the node, shared by every seedbox: the grant owns it,
// assigned once by root (docs/box.md, "Root assigns the node ports apps declare").
//
// With ServiceNodePortStaticSubrange (GA in 1.29) dynamic nodePorts come from the top of
// the range, falling into the bottom band only when it is exhausted, so a port there is
// never taken by a Service asking for "any free port" -- as happened to the chart's fixed
// 31111. Above the band a held port is still never reassigned; the exposure is only
// before the Service exists.
const (
	// nodePortRangeStart and nodePortRangeEnd are the default --service-node-port-range.
	// box cannot read an apiserver's own range, so it assumes the default: a
	// narrowed cluster refuses the port at apply, and cmd/box's portRangeHint turns
	// that refusal into the flag that widens it.
	nodePortRangeStart = 30000
	nodePortRangeEnd   = 32767
)

// A chart from before the catalog declared node ports has exactly one: qBittorrent's
// peer port, which a box pinned to that release still gets.
const (
	legacyTorrentApp     = "qbittorrent"
	legacyTorrentPortKey = "apps.qbittorrent.torrent.port"
)

// NodePort is one nodePort a Service holds. Service is that Service
// (namespace/name), so a refusal counts Services rather than numbers.
type NodePort struct {
	Port    int
	Service string
}

// staticBand is the part of a range reserved for ports picked by hand,
// [start, start+offset-1]. It mirrors calculateRangeOffset in
// pkg/registry/core/service/portallocator/allocator.go at the version
// charts/s5n/platform.yaml pins: `min(max(16, size/32), 128)`, and nothing for 16
// ports or fewer. The default range's band is its first 86: 30000-30085.
func staticBand(start, end int) (lo, hi int) {
	size := end - start + 1
	const (
		min  = 16
		max  = 128
		step = 32
	)
	if size <= min {
		// Kubernetes reserves nothing, so box has no band to pick from.
		return start, start - 1
	}
	offset := size / step
	if offset < min {
		offset = min
	}
	if offset > max {
		offset = max
	}
	return start, start + offset - 1
}

// pickPort answers one free port: the static band first, at random rather than the
// lowest, because boxes installed the same day would otherwise walk the band in step
// and collide on the next install. A full band falls through to the rest of the
// range, which Kubernetes assigns its own dynamic nodePorts from. held is every
// nodePort the cluster has, plus the ports this run already decided; a Service holds
// two entries when a number is shared over TCP and UDP, so a refusal counts names.
func pickPort(lo, hi int, held []NodePort, randInt func(int) int) (int, error) {
	used := make(map[int]bool, len(held))
	blocking := make(map[string]bool, len(held))
	for _, h := range held {
		used[h.Port] = true
		if h.Service != "" && h.Port >= lo && h.Port <= nodePortRangeEnd {
			blocking[h.Service] = true
		}
	}
	free := func(from, to int) []int {
		ports := make([]int, 0, to-from+1)
		for port := from; port <= to; port++ {
			if !used[port] {
				ports = append(ports, port)
			}
		}
		return ports
	}
	if ports := free(lo, hi); len(ports) > 0 {
		return ports[randInt(len(ports))], nil
	}
	if hi < nodePortRangeEnd {
		if ports := free(hi+1, nodePortRangeEnd); len(ports) > 0 {
			return ports[randInt(len(ports))], nil
		}
	}
	return 0, fmt.Errorf("a node port cannot be picked: every port in this cluster's NodePort range (%d-%d) is held by %d %s in this cluster",
		lo, nodePortRangeEnd, len(blocking), plural(len(blocking), "Service", "Services"))
}

// pickRandom is the default draw: crypto/rand, because a predictable port is one
// two boxes booting together can both pick.
func pickRandom(n int) int {
	if n <= 1 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		// crypto/rand does not fail on a running host; guessing beats refusing an
		// install over a random source.
		return 0
	}
	return int(v.Int64())
}

// declaredPorts is the catalog's node ports, or the one a chart from before the
// catalog declared them has.
func (d *Decision) declaredPorts() []catalog.NodePort {
	if ports := d.Catalog.NodePorts(); len(ports) > 0 {
		return ports
	}
	return []catalog.NodePort{{
		App:   legacyTorrentApp,
		Block: "torrent",
		Key:   legacyTorrentPortKey,
		Row:   "torrent port",
	}}
}

// decidePorts settles a grant port for every app root allows that declares one, in
// catalog order: a port is assigned when root allows the app, not when a user turns
// it on. It keeps what the grant says and picks only for a box with none, since a
// working port's peers learned it from the tracker; a port picked earlier in this
// run is held for the next.
//
// A row names only the apps this run chose: the others' ports are the grant's, held
// for the day the user switches the app on.
func (d *Decision) decidePorts(ctx context.Context, allowed, chosen []string, grantNow map[string]any, opts Options) (map[string]int, error) {
	running := allowed
	if len(opts.SwitchesOn) > 0 {
		running = append(append([]string{}, allowed...), opts.SwitchesOn...)
	}
	var ports []catalog.NodePort
	for _, p := range d.declaredPorts() {
		if !contains(running, p.App) {
			continue
		}
		// The release says whether the key exists: the chart ships no default for
		// a port, and one from before it has no key in its schema to fill in.
		declared, err := seedbox.Declares(d.Schema, strings.Split(p.Key, ".")...)
		if err != nil {
			return nil, err
		}
		if declared {
			ports = append(ports, p)
		}
	}
	if len(ports) == 0 {
		return nil, nil
	}
	out := make(map[string]int, len(ports))
	decided := make([]NodePort, 0, len(ports))
	var held []NodePort
	// reserved are the source ports this run keeps: a pick must not take one, because
	// the app whose peers learned that number comes later in catalog order.
	var reserved []NodePort
	// rows are said together, after the last pick: one block, so the column that
	// carries the port lines up down the whole list.
	var rows []say.Row
	read := false
	for _, p := range ports {
		shown := contains(chosen, p.App)
		if port, ok := intAt(grantNow, p.Key); ok && port > 0 {
			out[p.Key] = port
			decided = append(decided, NodePort{Port: port})
			continue
		}
		if !read {
			if d.NodePorts == nil {
				return nil, fmt.Errorf("%s is not set and box cannot read this cluster's Services to pick a free port: run box configure on the host box bootstrap set up, or as root", p.Key)
			}
			var err error
			held, err = d.NodePorts(ctx)
			if err != nil {
				return nil, fmt.Errorf("read this cluster's Services to pick a free %s: %w", p.Row, err)
			}
			for _, q := range ports {
				if port := opts.SourcePorts[q.Key]; port >= nodePortRangeStart && port <= nodePortRangeEnd && !portHeld(port, held) {
					reserved = append(reserved, NodePort{Port: port})
				}
			}
			read = true
		}
		taken := append(append([]NodePort{}, held...), decided...)
		// A migrated box's peers, and any forward the operator set, point at the
		// port the source announced. Keep it when a Service could hold it and
		// nothing does: the whole NodePort range is the test, not box's band, since
		// this number was not picked here and moving it costs the connections.
		if port := opts.SourcePorts[p.Key]; port >= nodePortRangeStart && port <= nodePortRangeEnd && !portHeld(port, taken) {
			if shown {
				rows = append(rows, say.Row{Mark: say.MarkNote, Name: p.Row, State: "kept", Facts: []string{fmt.Sprintf("%d from the source", port)}})
			}
			out[p.Key] = port
			decided = append(decided, NodePort{Port: port})
			continue
		}
		lo, hi := staticBand(nodePortRangeStart, nodePortRangeEnd)
		randInt := d.Rand
		if randInt == nil {
			randInt = pickRandom
		}
		port, err := pickPort(lo, hi, append(taken, reserved...), randInt)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Row, err)
		}
		if shown {
			rows = append(rows, say.Row{Mark: say.MarkNote, Name: p.Row, State: "picked", Facts: []string{fmt.Sprintf("%d", port)}})
		}
		out[p.Key] = port
		decided = append(decided, NodePort{Port: port})
	}
	d.report().Rows(rows)
	return out, nil
}

// AssignPorts is `box allow`'s picker: one port per allowed app that declares one,
// keeping what the grant already says and reading the cluster only for a port it
// lacks. The caller writes the answer into the grant.
func AssignPorts(ctx context.Context, cat *catalog.Catalog, schema []byte, allowed []string, grantNow map[string]any,
	nodePorts func(context.Context) ([]NodePort, error), rand func(int) int) (map[string]int, error) {
	d := &Decision{Catalog: cat, Schema: schema, NodePorts: nodePorts, Rand: rand}
	return d.decidePorts(ctx, allowed, allowed, grantNow, Options{})
}

// portHeld reports whether a Service in the cluster, or a port this run already
// decided, holds port.
func portHeld(port int, held []NodePort) bool {
	for _, h := range held {
		if h.Port == port {
			return true
		}
	}
	return false
}
