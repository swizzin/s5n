package release

import (
	"context"
	"strings"
	"testing"

	chartcommon "helm.sh/helm/v4/pkg/chart/common"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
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
