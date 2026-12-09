package release

import (
	"fmt"
	"strings"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// peerPortKey is qBittorrent's peer port, a node port shared with other boxes: a
// grant key (internal/seedbox/grant.go), never a values key.
const peerPortKey = "apps.qbittorrent.torrent.port"

// peerPortApp is the app that holds the port a chart from before the catalog
// declared node ports exposes.
const peerPortApp = "qbittorrent"

// legacyPeerPort is the chart's old default; a box from then has no port in
// either file and its release renders this one.
const legacyPeerPort = 31111

// keepPeerPort keeps a box's running node ports when neither file records them,
// and validates the result. Moving a port peers already announce would drop
// connections until the next announce, so the stored value (or, for qBittorrent,
// the chart's old 31111 default) is written instead. A first install with no port
// is refused: configure picks it. A chart without the key is left alone.
func keepPeerPort(values, deployed map[string]any, exists bool, cat *catalog.Catalog, schema []byte, r say.Reporter) error {
	for _, p := range declaredPorts(cat) {
		if !appEnabled(values, p.App) {
			continue
		}
		if _, recorded := portAt(values, p.Key); recorded {
			continue
		}
		if _, declared := valueAt(values, "apps."+p.App+"."+p.Block); !declared {
			// The chart does not carry the block: an older release has no port.
			continue
		}
		if !exists {
			// A first install has nothing to keep; picking needs configure.
			return fmt.Errorf("%s is not recorded in the grant: run `box configure` to pick one", p.Key)
		}
		switch port, ok := portAt(deployed, p.Key); {
		case ok:
			setValue(values, p.Key, port)
			r.Line(fmt.Sprintf("%s: %d (already this box's; kept)", p.Row, port))
		case p.App == peerPortApp:
			setValue(values, p.Key, legacyPeerPort)
			r.Line(fmt.Sprintf("%s: %d (the chart's old default, which this box's release runs; kept)", p.Row, legacyPeerPort))
		default:
			return fmt.Errorf("%s is not recorded in the grant: run `box configure` to pick one", p.Key)
		}
		if err := seedbox.Validate(schema, values); err != nil {
			return err
		}
	}
	return nil
}

// declaredPorts is the catalog's node ports. A chart from before the catalog
// declared them had one, qBittorrent's torrent port.
func declaredPorts(cat *catalog.Catalog) []catalog.NodePort {
	if cat != nil {
		if ports := cat.NodePorts(); len(ports) > 0 {
			return ports
		}
	}
	return []catalog.NodePort{{App: peerPortApp, Block: "torrent", Key: peerPortKey, Row: "torrent port"}}
}

// valueAt reads one dotted values path, if it is there.
func valueAt(values map[string]any, path string) (any, bool) {
	var cur any = values
	for _, key := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[key]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// setValue writes one dotted values path, creating the mappings on the way, so
// a release whose values omit the branch still gets a complete document.
func setValue(values map[string]any, path string, value any) {
	keys := strings.Split(path, ".")
	cur := values
	for i, key := range keys {
		if i == len(keys)-1 {
			cur[key] = value
			return
		}
		next, ok := cur[key].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[key] = next
		}
		cur = next
	}
}

// portAt is a node port; YAML gives an int, Helm a float64, so both count.
func portAt(values map[string]any, path string) (int, bool) {
	raw, ok := valueAt(values, path)
	if !ok {
		return 0, false
	}
	var port int
	switch v := raw.(type) {
	case int:
		port = v
	case int64:
		port = int(v)
	case float64:
		port = int(v)
	default:
		return 0, false
	}
	return port, port > 0
}

// appEnabled reports whether the values switch one app on.
func appEnabled(values map[string]any, app string) bool {
	entry, _ := valueAt(values, "apps."+app)
	on, _ := entry.(map[string]any)
	enabled, _ := on["enabled"].(bool)
	return enabled
}
