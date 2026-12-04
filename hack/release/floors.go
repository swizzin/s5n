package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v3"
)

// The chart's two version floors and the files that state them (docs/box.md, "A minimum box
// version"). Both are raised by hand at a cut, so each is checked: upgrade-from against the
// release hack/e2e-box.sh's upgrade scenario installs, and min-box by running the box it
// names against this release's catalog.
const (
	chartFile = "charts/s5n/Chart.yaml"
	e2eFile   = "hack/e2e-box.sh"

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

// e2eUpgradeFrom reads the release hack/e2e-box.sh's upgrade scenario installs. It is the
// file's one UPGRADE_FROM= assignment, beside the comment that ties it to the chart's floor.
var upgradeFromLine = regexp.MustCompile(`(?m)^UPGRADE_FROM=["']?([^"'\s]+)["']?[ \t]*$`)

func e2eUpgradeFrom(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	m := upgradeFromLine.FindSubmatch(b)
	if m == nil {
		return "", fmt.Errorf("%s has no UPGRADE_FROM= line: the upgrade scenario names the release it installs", path)
	}
	return string(m[1]), nil
}

// checkUpgradeFrom: the e2e's upgrade scenario installs the release the chart's floor names,
// or the two have drifted and the scenario proves a floor no user is promised.
func checkUpgradeFrom(chartPath, e2ePath string) (chartFloors, error) {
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
	return f, nil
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

// floorsCmd checks the chart's two floors. The first is cheap and runs on every pull
// request; the second builds the box the floor names, so it runs only at a cut.
func floorsCmd() error {
	f, err := checkUpgradeFrom(chartFile, e2eFile)
	if err != nil {
		return err
	}
	fmt.Printf("upgrade-from %s is the e2e's UPGRADE_FROM\n", f.UpgradeFrom)

	p := planner{root: "."}
	out, err := p.git("tag", "--list", tagPrefix+"*")
	if err != nil {
		return err
	}
	cut, err := cutInProgress(f.Version, strings.Fields(out))
	if err != nil {
		return err
	}
	if !cut {
		fmt.Fprintf(os.Stderr, "min-box: no cut in progress: %s is tagged or behind a tag above it\n", f.Version)
		return nil
	}
	if err := checkMinBoxCatalog(".", f); err != nil {
		return err
	}
	fmt.Printf("min-box %s reads this release's catalog\n", f.MinBox)
	return nil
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
