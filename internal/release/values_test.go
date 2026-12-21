package release

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// TestEffectiveValuesKeepsOldBoxPortAndBoxValuesOnRealChart runs the shared
// value pipeline on the shipped chart with a real grant-shaped grant, an old
// box whose grant records no qBittorrent peer port, and BoxValues: the deployed
// port and box-derived values reach the render, so the update comparison does
// not fail on the peer-port requirement.
func TestEffectiveValuesKeepsOldBoxPortAndBoxValuesOnRealChart(t *testing.T) {
	chart, err := loadChartDir(DevVersion, "../../charts/s5n")
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Load("../../charts/s5n")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	grant := filepath.Join(dir, "grant.yaml")
	values := filepath.Join(dir, "values.yaml")
	grantYAML := `namespace: testbox
login: alice
global:
  puid: 1000
  pgid: 1000
storage:
  data:
    path: /srv/s5n/data
  config:
    path: /srv/s5n/config
gateway:
  host: box.example.com
  parentRef:
    name: s5n
    namespace: s5n-gateway
networkPolicy:
  enabled: true
allow:
  - all
`
	if err := os.WriteFile(grant, []byte(grantYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(values, []byte("apps:\n  qbittorrent:\n    enabled: true\n  prowlarr:\n    enabled: true\n  jellyfin:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sb, err := seedbox.Load(grant, values)
	if err != nil {
		t.Fatal(err)
	}
	box := func(context.Context, Chart, func(string)) (map[string]any, error) {
		return map[string]any{
			"networkPolicy": map[string]any{"gatewayFrom": []any{map[string]any{
				"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "s5n-gateway"}},
			}}},
			"apps": map[string]any{"qbittorrent": map[string]any{"authBypass": []any{"10.244.0.0/16"}}},
		}, nil
	}
	deployed := func() (map[string]any, bool, error) {
		return map[string]any{"apps": map[string]any{"qbittorrent": map[string]any{
			"torrent": map[string]any{"port": 30042},
		}}}, true, nil
	}
	vals, err := EffectiveValues(context.Background(), sb, chart, Options{BoxValues: box}, cat, deployed, &say.Plain{W: io.Discard})
	if err != nil {
		t.Fatalf("EffectiveValues: %v", err)
	}
	if port, ok := portAt(vals, peerPortKey); !ok || port != 30042 {
		t.Fatalf("kept peer port = %d (ok=%v), want the deployed 30042", port, ok)
	}
	np, _ := vals["networkPolicy"].(map[string]any)
	if got, _ := np["gatewayFrom"].([]any); len(got) != 1 {
		t.Fatalf("networkPolicy.gatewayFrom = %#v, want the box overlay", np["gatewayFrom"])
	}
	qbt, _ := vals["apps"].(map[string]any)["qbittorrent"].(map[string]any)
	if got, _ := qbt["authBypass"].([]any); len(got) != 1 {
		t.Fatalf("qbittorrent.authBypass = %#v, want the box overlay", qbt["authBypass"])
	}
	if _, err := chart.Render(vals); err != nil {
		t.Fatalf("rendering the shipped chart with the values apply would use: %v", err)
	}
}
