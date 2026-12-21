package release

import (
	"context"
	"os"
	"strings"
	"testing"

	chartcommon "helm.sh/helm/v4/pkg/chart/common"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/release/common"
	v1release "helm.sh/helm/v4/pkg/release/v1"
)

// TestRecordedChartRendersItsTemplates proves the deployed release record keeps
// what Render needs: update renders the current chart without pulling it.
func TestRecordedChartRendersItsTemplates(t *testing.T) {
	h := helmWithReleases(t)
	template := `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: jellyfin
spec:
  template:
    metadata:
      labels:
        s5n.io/app: jellyfin
    spec:
      containers:
        - name: jellyfin
          image: {{ .Values.repository }}:{{ .Values.tag }}
          env:
            - name: MARKER
              value: {{ .Files.Get "marker.txt" | quote }}
`
	rel := &v1release.Release{
		Name:      h.Release,
		Namespace: h.Namespace,
		Version:   1,
		Info:      &v1release.Info{Status: common.StatusDeployed},
		Chart: &chartv2.Chart{
			Metadata: &chartv2.Metadata{Name: "s5n", Version: "0.9.0", APIVersion: "v2"},
			Values: map[string]any{
				"repository": "registry.example.com/seedbox/jellyfin",
				"tag":        "1.0.0",
			},
			Schema:    []byte(`{}`),
			Templates: []*chartcommon.File{{Name: "templates/statefulset.yaml", Data: []byte(template)}},
			Files:     []*chartcommon.File{{Name: "marker.txt", Data: []byte("from-record")}},
		},
	}
	if err := h.cfg.Releases.Create(rel); err != nil {
		t.Fatalf("store release: %v", err)
	}
	state, err := h.State(context.Background())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	rendered, err := state.Chart.Render(nil)
	if err != nil {
		t.Fatalf("Render recorded chart: %v", err)
	}
	if len(rendered) != 1 {
		t.Fatalf("rendered %d templates, want 1: %v", len(rendered), rendered)
	}
	for name, body := range rendered {
		if !strings.HasSuffix(name, "statefulset.yaml") {
			t.Fatalf("rendered key = %q", name)
		}
		for _, want := range []string{"registry.example.com/seedbox/jellyfin:1.0.0", "from-record", "s5n.io/app: jellyfin"} {
			if !strings.Contains(body, want) {
				t.Fatalf("rendered template missing %q:\n%s", want, body)
			}
		}
	}
}

func TestRenderErrorsOnMalformedTemplateAndSchema(t *testing.T) {
	badTemplate := Chart{Ref: "bad", loaded: &chartv2.Chart{
		Metadata:  &chartv2.Metadata{Name: "bad", Version: "1.0.0", APIVersion: "v2"},
		Templates: []*chartcommon.File{{Name: "templates/bad.yaml", Data: []byte(`{{ fail "boom" }}`)}},
	}}
	if _, err := badTemplate.Render(nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Render bad template = %v, want the template error", err)
	}
	badSchema := Chart{Ref: "bad-schema", loaded: &chartv2.Chart{
		Metadata: &chartv2.Metadata{Name: "bad-schema", Version: "1.0.0", APIVersion: "v2"},
		Schema:   []byte(`{"type":"object","required":["apps"]}`),
		Values:   map[string]any{},
	}}
	if _, err := badSchema.Render(map[string]any{}); err == nil || !strings.Contains(err.Error(), "schema") {
		t.Fatalf("Render bad schema = %v, want a schema refusal", err)
	}
	empty := Chart{Ref: "empty"}
	if _, err := empty.Render(nil); err == nil || !strings.Contains(err.Error(), "no chart to render") {
		t.Fatalf("Render empty = %v, want no chart refusal", err)
	}
}

// The chart's kubeVersion is a constraint on the real cluster. A pure compare
// render must not refuse the chart against Helm's compiled default capabilities.
func TestShippedChartRendersWithoutASyntheticKubeVersion(t *testing.T) {
	ch, err := loader.LoadDir("../../charts/s5n")
	if err != nil {
		t.Fatalf("load shipped chart: %v", err)
	}
	rawValues, err := os.ReadFile("../../charts/s5n/ci/all-apps-values.yaml")
	if err != nil {
		t.Fatalf("read shipped values: %v", err)
	}
	values, err := loader.LoadValues(strings.NewReader(string(rawValues)))
	if err != nil {
		t.Fatalf("load shipped values: %v", err)
	}
	rendered, err := Chart{Ref: "shipped", loaded: ch}.Render(values)
	if err != nil {
		t.Fatalf("Render shipped chart: %v", err)
	}
	if len(rendered) == 0 {
		t.Fatal("Render shipped chart returned no templates")
	}
}

func testSubchart(condition string, enabled bool) *chartv2.Chart {
	sub := &chartv2.Chart{
		Metadata: &chartv2.Metadata{APIVersion: "v2", Name: "sub", Version: "0.1.0", Type: "application"},
		Values:   map[string]any{},
		Templates: []*chartcommon.File{{Name: "templates/set.yaml", Data: []byte(`apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: subapp
spec:
  template:
    metadata:
      labels:
        s5n.io/app: subapp
    spec:
      containers:
        - name: subapp
          image: reg/sub:1
`)}},
	}
	dep := &chartv2.Dependency{Name: "sub", Version: "0.1.0"}
	if condition != "" {
		dep.Condition = condition
	}
	root := &chartv2.Chart{
		Metadata: &chartv2.Metadata{APIVersion: "v2", Name: "root", Version: "0.1.0", Type: "application",
			Dependencies: []*chartv2.Dependency{dep}},
		Values: map[string]any{"sub": map[string]any{"enabled": enabled}},
		Templates: []*chartcommon.File{{Name: "templates/root.yaml", Data: []byte(`apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: rootapp
spec:
  template:
    metadata:
      labels:
        s5n.io/app: rootapp
    spec:
      containers:
        - name: rootapp
          image: reg/root:1
`)}},
	}
	root.AddDependency(sub)
	return root
}

func TestRenderProcessesDisabledSubchartOnACopy(t *testing.T) {
	ch := testSubchart("sub.enabled", false)
	rendered, err := Chart{Ref: "root", loaded: ch}.Render(nil)
	if err != nil {
		t.Fatalf("Render disabled subchart: %v", err)
	}
	for name := range rendered {
		if strings.Contains(name, "charts/sub/") {
			t.Fatalf("Render included disabled subchart template %q", name)
		}
	}
	rendered, err = Chart{Ref: "root", loaded: ch}.Render(map[string]any{"sub": map[string]any{"enabled": true}})
	if err != nil {
		t.Fatalf("Render enabled subchart after disabled: %v", err)
	}
	found := false
	for name := range rendered {
		if strings.Contains(name, "charts/sub/") {
			found = true
		}
	}
	if !found {
		t.Fatal("Render lost the subchart after rendering it disabled once")
	}
}

func TestRecordedChartWithSubchartsUsesTheRenderedManifest(t *testing.T) {
	loaded := testSubchart("", true)
	fresh, err := Chart{Ref: "root", loaded: loaded}.Render(nil)
	if err != nil {
		t.Fatalf("Render fresh subchart: %v", err)
	}
	var docs []string
	for _, body := range fresh {
		docs = append(docs, body)
	}
	manifest := strings.Join(docs, "\n---\n")

	h := helmWithReleases(t)
	rel := &v1release.Release{
		Name: h.Release, Namespace: h.Namespace, Version: 1,
		Info:     &v1release.Info{Status: common.StatusDeployed},
		Chart:    loaded,
		Manifest: manifest,
	}
	if err := h.cfg.Releases.Create(rel); err != nil {
		t.Fatalf("store release: %v", err)
	}
	state, err := h.State(context.Background())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	recorded, err := state.Chart.Render(nil)
	if err != nil {
		t.Fatalf("Render recorded chart: %v", err)
	}
	if len(recorded) != 1 || !strings.Contains(recorded["release-manifest"], "subapp") {
		t.Fatalf("recorded render = %v, want the recorded manifest with subapp", recorded)
	}
}

func TestRecordedChartWithoutSubchartsOrManifestRefusesToGuess(t *testing.T) {
	loaded := testSubchart("", true)
	h := helmWithReleases(t)
	rel := &v1release.Release{
		Name: h.Release, Namespace: h.Namespace, Version: 1,
		Info:  &v1release.Info{Status: common.StatusDeployed},
		Chart: loaded,
	}
	if err := h.cfg.Releases.Create(rel); err != nil {
		t.Fatalf("store release: %v", err)
	}
	state, err := h.State(context.Background())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if _, err := state.Chart.Render(nil); err == nil || !strings.Contains(err.Error(), "no rendered manifest") {
		t.Fatalf("Render malformed recorded chart = %v, want the no-manifest refusal", err)
	}
}
