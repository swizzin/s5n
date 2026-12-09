package release

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// K0sVersion is a k0s release tag in the two parts a hop compares: the Kubernetes
// version, and the respin n of +k0s.n. semver reads the respin as build metadata, so it
// says v1.37.2+k0s.0 and v1.37.2+k0s.1 are the same release; they are not.
type K0sVersion struct {
	Version *semver.Version
	// Respin is n from +k0s.n, 0 for the first build of a Kubernetes version.
	Respin int
}

// ParseK0sVersion reads a k0s release tag such as v1.37.2+k0s.1.
func ParseK0sVersion(tag string) (K0sVersion, error) {
	v, err := semver.NewVersion(strings.TrimSpace(tag))
	if err != nil {
		return K0sVersion{}, fmt.Errorf("k0s release %q is not a version: %v", tag, err)
	}
	respin := 0
	if meta := v.Metadata(); meta != "" {
		// The one metadata k0s publishes is k0s.n; anything else is a tag box has never
		// seen and must not read as a respin.
		n, ok := strings.CutPrefix(meta, "k0s.")
		if ok {
			if parsed, err := strconv.Atoi(n); err == nil {
				respin = parsed
			}
		}
	}
	return K0sVersion{Version: v, Respin: respin}, nil
}

// Minor is the Kubernetes minor: 37 for v1.37.2+k0s.1. Kubernetes moves one at a time.
func (v K0sVersion) Minor() uint64 { return v.Version.Minor() }

// Same is one release and one respin.
func (v K0sVersion) Same(o K0sVersion) bool {
	return v.Version.Equal(o.Version) && v.Respin == o.Respin
}

// Newer orders releases as k0s publishes them: the Kubernetes version first, then the
// respin, which semver alone compares equal.
func (v K0sVersion) Newer(o K0sVersion) bool {
	if !v.Version.Equal(o.Version) {
		return v.Version.GreaterThan(o.Version)
	}
	return v.Respin > o.Respin
}

// String is the tag as k0s names it.
func (v K0sVersion) String() string { return v.Version.Original() }
