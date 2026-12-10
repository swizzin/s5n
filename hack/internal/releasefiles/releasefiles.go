// Package releasefiles is the two file sets that a release and a change selection both
// answer from: the chart files an automatic release moves, and the files that change on main
// without shipping anything or being asserted by any test.
//
// It is a package because two commands ask the same question -- hack/release decides what
// may be tagged and tested, hack/changes what a diff runs -- and a second copy of either set
// would let a run scope itself by a file the release job disagrees about. The import is
// internal to hack/, so no product code can reach it.
package releasefiles

// The chart files an automatic release moves: the app images it blesses and the platform
// pins box installs. A platform patch ships in the chart (docs/box.md, "The platform layer"),
// so both are chart releases.
const (
	Variants = "charts/s5n/variants.yaml"
	Platform = "charts/s5n/platform.yaml"
)

// Released is every path an automatic release may have moved; anything else is a
// maintainer's release, because CI has not proven it safe to publish unattended.
var Released = map[string]bool{
	Variants: true,
	Platform: true,
}

// Inert is every path that changes on main without changing what a release is or what an
// e2e asserts: Renovate reads its config from main, nothing ships it, and no test reads it.
// A workflow is not inert, because it decides what the release and the tests do.
var Inert = map[string]bool{
	".github/renovate.json": true,
}
