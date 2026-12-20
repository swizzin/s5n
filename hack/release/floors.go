package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/update"
)

// The chart's two version floors and the files that state them (docs/box.md, "A minimum box
// version"). Both are raised by hand at a cut, so each is checked: upgrade-from against the
// release the e2e's upgrade scenario (hack/e2e/scenarios/upgrade.sh) installs, and min-box
// by running the box it names against this release's catalog.
const (
	chartFile = "charts/s5n/Chart.yaml"
	e2eFile   = "hack/e2e/scenarios/upgrade.sh"
	// oldBoxFile is the old-box scenario: it installs the floor's predecessor and the
	// shipped floor table steps over it (hack/e2e-k0s.sh old-box).
	oldBoxFile = "hack/e2e/scenarios/old-box.sh"

	minBoxKey      = "box.s5n/min-box"
	upgradeFromKey = "box.s5n/upgrade-from"
	boxTagPrefix   = "box-v"
)

// chartFloors is the release Chart.yaml describes, as its annotations state it.
type chartFloors struct {
	Version     string
	MinBox      string
	UpgradeFrom string
}

func readChartFloors(path string) (chartFloors, error) {
	var f chartFloors
	b, err := os.ReadFile(path)
	if err != nil {
		return f, err
	}
	var doc struct {
		Version     string            `yaml:"version"`
		Annotations map[string]string `yaml:"annotations"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	f.Version = strings.TrimSpace(doc.Version)
	f.MinBox = strings.TrimSpace(doc.Annotations[minBoxKey])
	f.UpgradeFrom = strings.TrimSpace(doc.Annotations[upgradeFromKey])
	return f, nil
}

// e2eUpgradeFrom reads the release the e2e's upgrade scenario installs. It is the
// file's one UPGRADE_FROM= assignment, beside the comment that ties it to the chart's floor.
var upgradeFromLine = regexp.MustCompile(`(?m)^UPGRADE_FROM=["']?([^"'\s]+)["']?[ \t]*$`)

func e2eUpgradeFrom(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	matches := upgradeFromLine.FindAllSubmatch(b, -1)
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("%s has no UPGRADE_FROM= line: the upgrade scenario names the release it installs", path)
	case 1:
		return string(matches[0][1]), nil
	default:
		return "", fmt.Errorf("%s has %d UPGRADE_FROM= lines: a scenario must name one release", path, len(matches))
	}
}

// checkUpgradeFrom: the e2e's upgrade scenario installs the release the chart's floor names,
// and any old-box scenario installs a release below it that the shipped floor table steps over.
func checkUpgradeFrom(chartPath, e2ePath string, oldBoxPaths ...string) (chartFloors, error) {
	f, err := readChartFloors(chartPath)
	if err != nil {
		return f, err
	}
	if f.UpgradeFrom == "" {
		return f, fmt.Errorf("%s has no %s annotation: box update has no floor to stop at", chartPath, upgradeFromKey)
	}
	e2e, err := e2eUpgradeFrom(e2ePath)
	if err != nil {
		return f, err
	}
	if e2e != f.UpgradeFrom {
		return f, fmt.Errorf("%s's UPGRADE_FROM is %s but %s's %s is %s: the upgrade scenario installs the release the floor names",
			e2ePath, e2e, chartPath, upgradeFromKey, f.UpgradeFrom)
	}
	for _, oldBoxPath := range oldBoxPaths {
		if err := checkOldBoxUpgradeFrom(oldBoxPath, chartPath, f.UpgradeFrom); err != nil {
			return f, err
		}
	}
	return f, nil
}

// checkOldBoxUpgradeFrom: an old-box scenario starts below the chart's upgrade-from and
// the shipped floor table has a stepping stone for its release.
func checkOldBoxUpgradeFrom(path, chartPath, chartUpgradeFrom string) error {
	from, err := e2eUpgradeFrom(path)
	if err != nil {
		return err
	}
	fromV, err := semver.NewVersion(strings.TrimSpace(from))
	if err != nil {
		return fmt.Errorf("%s's UPGRADE_FROM %q is not a version: %v", path, from, err)
	}
	upgradeFrom, err := semver.NewVersion(strings.TrimSpace(chartUpgradeFrom))
	if err != nil {
		return fmt.Errorf("%s: %s %q is not a version: %v", chartPath, upgradeFromKey, chartUpgradeFrom, err)
	}
	if !fromV.LessThan(upgradeFrom) {
		return fmt.Errorf("%s's UPGRADE_FROM is %s, not below %s's %s %s: an old-box scenario installs a release below the floor",
			path, from, chartPath, upgradeFromKey, chartUpgradeFrom)
	}
	step, err := update.NextStone(from, update.InstallFloor, update.FloorHistory,
		[]release.Published{{Version: update.InstallFloor, MinBox: update.InstallFloor}})
	if err != nil {
		return fmt.Errorf("%s's UPGRADE_FROM %s is not covered by box's install floor table: %w", path, from, err)
	}
	if step == nil {
		return fmt.Errorf("%s's UPGRADE_FROM is %s, not below the install floor %s", path, from, update.InstallFloor)
	}
	return nil
}

// cutInProgress reports whether Chart.yaml's version is a release still to be tagged: no
// s5n-v<version> tag exists and the version is above every s5n-v* tag. Between releases the
// version is already tagged, or lags an automatic patch release cut above it.
func cutInProgress(version string, tags []string) (bool, error) {
	v, err := semver.NewVersion(version)
	if err != nil {
		return false, fmt.Errorf("%s version %q is not a version: %w", chartFile, version, err)
	}
	for _, tag := range tags {
		sv, err := semver.NewVersion(strings.TrimPrefix(strings.TrimSpace(tag), tagPrefix))
		if err != nil {
			continue
		}
		if !sv.LessThan(v) {
			return false, nil
		}
	}
	return true, nil
}

// floorsCmd checks the chart's three floors and box's install floor. The first is cheap and
// runs on every pull request, the second is a file against the tag before it, and the third
// builds the box the floor names, so it runs only at a cut.
func floorsCmd() error {
	f, err := checkUpgradeFrom(chartFile, e2eFile, oldBoxFile)
	if err != nil {
		return err
	}
	fmt.Printf("upgrade-from %s is the e2e's UPGRADE_FROM\n", f.UpgradeFrom)

	p := planner{root: "."}
	out, err := p.git("tag", "--list", tagPrefix+"*")
	if err != nil {
		return err
	}
	tags := strings.Fields(out)
	if err := checkK0sMinor(p, platformFile, tags); err != nil {
		return err
	}

	cut, err := cutInProgress(f.Version, tags)
	if err != nil {
		return err
	}
	boxOut, err := p.git("tag", "--list", boxTagPrefix+"*")
	if err != nil {
		return err
	}
	if err := checkInstallFloor(f, strings.Fields(boxOut), cut); err != nil {
		return err
	}
	fmt.Printf("install floor %s is at or below upgrade-from %s\n", update.InstallFloor, f.UpgradeFrom)
	if !cut {
		fmt.Fprintf(os.Stderr, "min-box: no cut in progress: %s is tagged or behind a tag above it\n", f.Version)
		return nil
	}
	own, err := minBoxIsThisRelease(f)
	if err != nil {
		return err
	}
	if own {
		// The floor is the box this cut ships: built from this tree, whose own tests
		// load this catalog, and with no box-v tag until the cut is tagged.
		fmt.Printf("min-box %s is this release's own box: it reads the catalog it ships with\n", f.MinBox)
		return nil
	}
	if err := checkMinBoxCatalog(".", f); err != nil {
		return err
	}
	fmt.Printf("min-box %s reads this release's catalog\n", f.MinBox)
	return nil
}

// checkInstallFloor checks box's compiled-in install floor table against the chart and its
// published box tags.
func checkInstallFloor(f chartFloors, boxTags []string, cut bool) error {
	return checkFloorTable(update.FloorHistory, update.InstallFloor, f, boxTags, cut)
}

// checkFloorTable validates a floor table, holds the floor at or below the chart's
// upgrade-from, and requires each stone to be a published box tag outside a cut.
func checkFloorTable(history []update.FloorRaise, installFloor string, f chartFloors, boxTags []string, cut bool) error {
	if err := update.ValidateFloorHistory(history, installFloor); err != nil {
		return fmt.Errorf("box's install floor table: %w", err)
	}
	floor, err := semver.NewVersion(installFloor)
	if err != nil {
		return fmt.Errorf("box's install floor %q is not a version: %w", installFloor, err)
	}
	if f.UpgradeFrom == "" {
		return fmt.Errorf("%s has no %s annotation", chartFile, upgradeFromKey)
	}
	upgradeFrom, err := semver.NewVersion(f.UpgradeFrom)
	if err != nil {
		return fmt.Errorf("%s: %s %q is not a version: %v", chartFile, upgradeFromKey, f.UpgradeFrom, err)
	}
	if floor.GreaterThan(upgradeFrom) {
		return fmt.Errorf("box's install floor %s is above %s's %s %s: box would refuse an install the chart says it upgrades from",
			installFloor, chartFile, upgradeFromKey, f.UpgradeFrom)
	}
	if cut {
		return nil
	}
	for _, row := range history {
		tag := boxTagPrefix + row.Stone
		if !slices.Contains(boxTags, tag) {
			return fmt.Errorf("box's install floor table names stepping-stone box %s, but there is no %s tag: a stone is a published box release",
				row.Stone, tag)
		}
	}
	return nil
}

// minBoxIsThisRelease reports whether min-box names the chart's own version: a release
// whose catalog no earlier box reads raises the floor to the box it ships.
func minBoxIsThisRelease(f chartFloors) (bool, error) {
	if f.MinBox == "" {
		return false, nil
	}
	floor, err := semver.NewVersion(f.MinBox)
	if err != nil {
		return false, fmt.Errorf("%s: min-box %q is not a version: %w", chartFile, f.MinBox, err)
	}
	version, err := semver.NewVersion(f.Version)
	if err != nil {
		return false, fmt.Errorf("%s: version %q is not a version: %w", chartFile, f.Version, err)
	}
	if floor.GreaterThan(version) {
		return false, fmt.Errorf("%s names min-box %s above its own version %s: no box at that floor can exist", chartFile, f.MinBox, f.Version)
	}
	return floor.Equal(version), nil
}

// checkK0sMinor refuses a k0s pin that skips a minor from the previous published release:
// box moves k0s one minor per hop, and a minor no release pinned leaves a box with no
// published release to hop through (docs/box.md, "The cluster itself").
func checkK0sMinor(p planner, path string, tags []string) error {
	next, err := readPlatformK0s(path)
	if err != nil {
		return err
	}
	prev, tag, err := previousK0s(p, tags)
	if err != nil || tag == "" {
		// No release before this one, or one from before the platform layer: nothing to
		// compare against, and a first release sets the floor.
		return err
	}
	if err := k0sOneMinor(path, next, tag, prev); err != nil {
		return err
	}
	fmt.Printf("k0s %s is within one minor of %s's %s\n", next, tag, prev)
	return nil
}

// k0sOneMinor is the rule itself, over two pins: the working tree's and the release before
// it.
func k0sOneMinor(path, next, tag, prev string) error {
	old, err := release.ParseK0sVersion(prev)
	if err != nil {
		return fmt.Errorf("release %s pins k0s %q: %w", tag, prev, err)
	}
	want, err := release.ParseK0sVersion(next)
	if err != nil {
		return fmt.Errorf("%s pins k0s %q: %w", path, next, err)
	}
	if want.Minor() > old.Minor()+1 {
		return fmt.Errorf("%s pins k0s %s, two minors above %s's %s: box moves k0s one minor per hop, so a box on %s would have no published release to hop through",
			path, next, tag, prev, tag)
	}
	return nil
}

// readPlatformK0s is the k0s pin of the working tree's platform.yaml, through the parser
// box reads it with.
func readPlatformK0s(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	pins, err := release.ParseVersions(b)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return pins.K0s, nil
}

// previousK0s is the highest published release's k0s pin and the tag it was read from. A
// tag with no platform.yaml is a release from before the platform layer, and no previous
// pin to compare with.
func previousK0s(p planner, tags []string) (string, string, error) {
	var newest *semver.Version
	tag := ""
	for _, t := range tags {
		v, err := semver.NewVersion(strings.TrimPrefix(strings.TrimSpace(t), tagPrefix))
		if err != nil {
			continue
		}
		if newest == nil || v.GreaterThan(newest) {
			newest, tag = v, strings.TrimSpace(t)
		}
	}
	if tag == "" {
		return "", "", nil
	}
	b, err := p.git("show", tag+":"+platformFile)
	if err != nil {
		// The file did not exist at that tag: no pin to skip a minor from.
		return "", "", nil
	}
	pins, err := release.ParseVersions([]byte(b))
	if err != nil {
		return "", "", fmt.Errorf("%s at %s: %w", platformFile, tag, err)
	}
	return pins.K0s, tag, nil
}

// floorCheckProgram is what runs inside the box-v<min-box> tree: that tree's own catalog
// loader, reading this release's chart directory, which is what an older box does with the
// chart it pulls. It is written into the scratch tree, never committed there.
const floorCheckProgram = `package main

import (
	"fmt"
	"os"

	"github.com/swizzin/s5n/internal/catalog"
)

func main() {
	if _, err := catalog.Load(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`

// checkMinBoxCatalog runs the box-v<min-box> tree's catalog.Load against this release's
// charts/s5n, so a catalog field or rule an older box refuses stops the cut.
func checkMinBoxCatalog(root string, f chartFloors) error {
	if f.MinBox == "" {
		return fmt.Errorf("%s has no %s annotation", chartFile, minBoxKey)
	}
	tag := boxTagPrefix + f.MinBox
	p := planner{root: root}
	if _, err := p.git("rev-parse", "--verify", "--quiet", "refs/tags/"+tag); err != nil {
		return fmt.Errorf("%s names min-box %s, but there is no %s tag: no box at that floor to check this release against",
			chartFile, f.MinBox, tag)
	}
	chartDir, err := filepath.Abs(filepath.Join(root, "charts", "s5n"))
	if err != nil {
		return err
	}

	dir, err := os.MkdirTemp("", "s5n-floors-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tree := filepath.Join(dir, "tree")
	if _, err := p.git("worktree", "add", "--detach", tree, tag); err != nil {
		return err
	}
	defer func() { _, _ = p.git("worktree", "remove", "--force", tree) }()

	program := filepath.Join(tree, "hack", "floorcheck")
	if err := os.MkdirAll(program, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(program, "main.go"), []byte(floorCheckProgram), 0o644); err != nil {
		return err
	}

	cmd := exec.Command("go", "build", "-o", filepath.Join(dir, "floorcheck"), "./hack/floorcheck")
	cmd.Dir = tree
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("building min-box %s's catalog check: %v: %s", f.MinBox, err, strings.TrimSpace(string(out)))
	}

	cmd = exec.Command(filepath.Join(dir, "floorcheck"), chartDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("a box at min-box %s refuses this release's catalog: raise %s to %s: %v: %s",
				f.MinBox, minBoxKey, f.Version, err, msg)
		}
		return fmt.Errorf("a box at min-box %s refuses this release's catalog: raise %s to %s: %v",
			f.MinBox, minBoxKey, f.Version, err)
	}
	return nil
}
