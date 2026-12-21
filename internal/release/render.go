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
	// Helm's JSON release record drops subchart dependency objects. The release
	// also stores the manifest it rendered, so use that current side rather than
	// silently comparing a chart whose subcharts disappeared.
	if len(ch.Dependencies()) == 0 && len(ch.Metadata.Dependencies) > 0 {
		if c.manifest == "" {
			return nil, fmt.Errorf("chart %s: Helm's release record kept no subchart templates and no rendered manifest", c.label())
		}
		return map[string]string{"release-manifest": c.manifest}, nil
	}
	// Process condition/tag-disabled subcharts as Helm's install and upgrade do,
	// on a copy: Render must not mutate the chart shared by later comparisons.
	if len(ch.Dependencies()) > 0 {
		ch = cloneChart(ch)
		if err := chartutil.ProcessDependencies(ch, common.Values(values)); err != nil {
			return nil, fmt.Errorf("render chart %s: dependencies: %w", c.label(), err)
		}
	}
	caps := common.DefaultCapabilities.Copy()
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

// cloneChart copies the chart fields ProcessDependencies changes (metadata,
// dependency graph and values), sharing read-only templates/files. The copy is
// independent so one Render's disabled subcharts do not affect the next.
func cloneChart(ch *chartv2.Chart) *chartv2.Chart {
	if ch == nil {
		return nil
	}
	out := *ch
	if ch.Metadata != nil {
		md := *ch.Metadata
		if len(ch.Metadata.Dependencies) > 0 {
			md.Dependencies = make([]*chartv2.Dependency, len(ch.Metadata.Dependencies))
			for i, dep := range ch.Metadata.Dependencies {
				if dep == nil {
					continue
				}
				copyDep := *dep
				if dep.ImportValues != nil {
					copyDep.ImportValues = append([]any(nil), dep.ImportValues...)
				}
				md.Dependencies[i] = &copyDep
			}
		}
		out.Metadata = &md
	}
	if ch.Values != nil {
		out.Values = cloneChartValue(ch.Values).(map[string]any)
	}
	out.SetDependencies()
	for _, dep := range ch.Dependencies() {
		out.AddDependency(cloneChart(dep))
	}
	return &out
}

func cloneChartValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = cloneChartValue(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = cloneChartValue(val)
		}
		return out
	default:
		return v
	}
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
