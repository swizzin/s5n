package release

import (
	"bytes"
	"fmt"

	"helm.sh/helm/v4/pkg/chart/common"
	commonutil "helm.sh/helm/v4/pkg/chart/common/util"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"helm.sh/helm/v4/pkg/engine"
)

// Render runs the chart through Helm's own values coalescing, schema validation
// and template engine without a cluster: lookup returns empty. It returns the
// rendered templates keyed by chart path. The release name and namespace are
// box's own, since a comparison of two renders uses the same values on both sides.
func (c Chart) Render(values map[string]any) (map[string]string, error) {
	ch, err := c.renderChart()
	if err != nil {
		return nil, err
	}
	if ch.Metadata == nil {
		return nil, fmt.Errorf("chart %s: no Chart.yaml", c.label())
	}
	caps := common.DefaultCapabilities.Copy()
	if ch.Metadata.KubeVersion != "" && !chartutil.IsCompatibleRange(ch.Metadata.KubeVersion, caps.KubeVersion.String()) {
		return nil, fmt.Errorf("chart %s requires kubeVersion %s, which is incompatible with %s",
			c.label(), ch.Metadata.KubeVersion, caps.KubeVersion.Version)
	}
	opts := common.ReleaseOptions{
		Name:      ReleaseName,
		Namespace: ReleaseName,
		Revision:  1,
		IsUpgrade: true,
	}
	renderValues, err := commonutil.ToRenderValuesWithSchemaValidation(ch, values, opts, caps, false)
	if err != nil {
		return nil, fmt.Errorf("render chart %s: %w", c.label(), err)
	}
	rendered, err := engine.Render(ch, renderValues)
	if err != nil {
		return nil, fmt.Errorf("render chart %s: %w", c.label(), err)
	}
	return rendered, nil
}

// renderChart is the chart as Helm holds it, or the pulled archive loaded the
// same way. Upgrade still opens the archive to install, so it never shares this value.
func (c Chart) renderChart() (*chartv2.Chart, error) {
	if c.loaded != nil {
		return c.loaded, nil
	}
	if len(c.Archive) == 0 {
		return nil, fmt.Errorf("chart %s: no chart to render", c.label())
	}
	ch, err := loader.LoadArchive(bytes.NewReader(c.Archive))
	if err != nil {
		return nil, fmt.Errorf("chart %s: %w", c.label(), err)
	}
	return ch, nil
}

func (c Chart) label() string {
	switch {
	case c.Ref != "":
		return c.Ref
	case c.Name != "" && c.Version != "":
		return c.Name + " " + c.Version
	case c.Name != "":
		return c.Name
	default:
		return "release"
	}
}
