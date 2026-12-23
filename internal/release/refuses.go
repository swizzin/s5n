package release

import (
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/engine"
)

// Accepts returns a check that renders the chart in memory and answers with what it refuses:
// the chart holds rules the catalog does not, such as a Seerr set up against Plex (#546).
func (c Chart) Accepts(namespace string) (func(values map[string]any) error, error) {
	chrt, err := c.open()
	if err != nil {
		return nil, err
	}
	return func(values map[string]any) error {
		full, err := util.ToRenderValues(chrt, values, common.ReleaseOptions{Name: ReleaseName, Namespace: namespace, IsUpgrade: true}, nil)
		if err != nil {
			return err
		}
		_, err = engine.Render(chrt, full)
		return err
	}, nil
}
