package update

import (
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/swizzin/s5n/internal/release"
)

// InstallFloor is the oldest installed chart release this box updates, applies
// or rolls back from; it equals the chart's box.s5n/upgrade-from.
const InstallFloor = "0.8.32"

// firstFloor is the install floor before any raise.
const firstFloor = "0.6.0"

// FloorRaise is one raise of the install floor (docs/box.md, "An install floor").
type FloorRaise struct {
	// Floor is the oldest installed release box releases after Stone read.
	Floor string
	// Stone is the newest box that still reads installs from the preceding floor.
	Stone string
}

// FloorHistory lists every raise of InstallFloor, oldest first.
var FloorHistory = []FloorRaise{{Floor: "0.8.32", Stone: "0.8.32"}}

// StoneStep is one stepping-stone run: box Stone moves an install from Installed
// to Reach, stepping over Floor.
type StoneStep struct {
	Installed string
	Stone     string
	Floor     string
	Reach     string
}

// ValidateFloorHistory checks the compiled-in floor table: every row is a pair
// of versions, floors rise from firstFloor and stones get newer, and the last
// floor is installFloor. A raised floor with no row is refused.
func ValidateFloorHistory(history []FloorRaise, installFloor string) error {
	floorV, err := semver.NewVersion(strings.TrimSpace(installFloor))
	if err != nil {
		return fmt.Errorf("install floor %q is not a version: %v", installFloor, err)
	}
	prevFloor := semver.MustParse(firstFloor)
	var prevStone *semver.Version
	for i, row := range history {
		fv, err := semver.NewVersion(strings.TrimSpace(row.Floor))
		if err != nil {
			return fmt.Errorf("floor raise %d: floor %q is not a version: %v", i+1, row.Floor, err)
		}
		sv, err := semver.NewVersion(strings.TrimSpace(row.Stone))
		if err != nil {
			return fmt.Errorf("floor raise %d: stone %q is not a version: %v", i+1, row.Stone, err)
		}
		if !fv.GreaterThan(prevFloor) {
			return fmt.Errorf("floor raise %d: floor %s does not rise above %s", i+1, row.Floor, prevFloor)
		}
		if prevStone != nil && !sv.GreaterThan(prevStone) {
			return fmt.Errorf("floor raise %d: stone %s is not newer than %s", i+1, row.Stone, history[i-1].Stone)
		}
		prevFloor, prevStone = fv, sv
	}
	if len(history) == 0 && !prevFloor.Equal(floorV) {
		return fmt.Errorf("install floor %s is raised from %s with no stepping stone. Add a row to FloorHistory", installFloor, firstFloor)
	}
	if len(history) > 0 && !prevFloor.Equal(floorV) {
		return fmt.Errorf("install floor %s is not the last raised floor %s", installFloor, history[len(history)-1].Floor)
	}
	return nil
}

// BelowFloor reports whether installed is older than floor; an unreadable
// version is an error.
func BelowFloor(installed, floor string) (bool, error) {
	iv, err := semver.NewVersion(strings.TrimSpace(installed))
	if err != nil {
		return false, fmt.Errorf("installed release %q is not a version: %v", installed, err)
	}
	fv, err := semver.NewVersion(strings.TrimSpace(floor))
	if err != nil {
		return false, fmt.Errorf("install floor %q is not a version: %v", floor, err)
	}
	return iv.LessThan(fv), nil
}

// checkFloor refuses an install below floor: only box update steps over it.
func checkFloor(installed, floor string) error {
	below, err := BelowFloor(installed, floor)
	if err != nil {
		return err
	}
	if !below {
		return nil
	}
	return fmt.Errorf("installed release %s is below the install floor %s. Run `sudo box update` first", installed, floor)
}

// CheckInstallFloor refuses an installed release below this box's InstallFloor.
func CheckInstallFloor(installed string) error {
	return checkFloor(installed, InstallFloor)
}

// CheckOldestRelease refuses an install older than firstFloor, which no floor
// row reads. NextStone, PlanStones and the stone pass share this refusal so an
// old install never reaches the registry or a stone that would refuse it.
func CheckOldestRelease(installed string) error {
	iv, err := semver.NewVersion(strings.TrimSpace(installed))
	if err != nil {
		return fmt.Errorf("installed release %q is not a version: %v", installed, err)
	}
	return checkOldestVersion(installed, iv)
}

func checkOldestVersion(installed string, iv *semver.Version) error {
	if iv.LessThan(semver.MustParse(firstFloor)) {
		return fmt.Errorf("installed release %s is older than %s, the oldest release box updates. Reinstall and run `sudo box bootstrap` again", installed, firstFloor)
	}
	return nil
}

// NextStone returns the one stepping stone that moves installed over floor, or
// nil when installed is at or above floor. An install older than firstFloor is
// refused explicitly: no row reads it. The stone is the row whose floor range
// holds installed, and its reach is the newest published chart whose min-box
// the stone meets.
func NextStone(installed, floor string, history []FloorRaise, releases []release.Published) (*StoneStep, error) {
	if err := ValidateFloorHistory(history, floor); err != nil {
		return nil, err
	}
	below, err := BelowFloor(installed, floor)
	if err != nil {
		return nil, err
	}
	if !below {
		return nil, nil
	}
	iv, err := semver.NewVersion(strings.TrimSpace(installed))
	if err != nil {
		return nil, err
	}
	if err := checkOldestVersion(installed, iv); err != nil {
		return nil, err
	}
	matched := -1
	var prev *semver.Version
	for i, row := range history {
		fv, err := semver.NewVersion(strings.TrimSpace(row.Floor))
		if err != nil {
			return nil, err
		}
		if (prev == nil || !iv.LessThan(prev)) && iv.LessThan(fv) {
			matched = i
			break
		}
		prev = fv
	}
	if matched < 0 {
		return nil, fmt.Errorf("no stepping stone takes release %s over the install floor %s. This is a bug in box; please report it", installed, floor)
	}
	row := history[matched]
	reach, err := stoneReach(row.Stone, releases)
	if err != nil {
		return nil, err
	}
	rowFloor, err := semver.NewVersion(strings.TrimSpace(row.Floor))
	if err != nil {
		return nil, err
	}
	reachV, err := semver.NewVersion(strings.TrimSpace(reach))
	if err != nil {
		return nil, err
	}
	if reachV.LessThan(rowFloor) {
		return nil, fmt.Errorf("stepping-stone box %s reaches chart %s, below the floor %s it must step over: the floor table or the published releases are wrong", row.Stone, reach, row.Floor)
	}
	return &StoneStep{Installed: installed, Stone: row.Stone, Floor: row.Floor, Reach: reach}, nil
}

// PlanStones simulates each stone's reach to list every stone an install below
// floor would run, oldest first.
func PlanStones(installed, floor string, history []FloorRaise, releases []release.Published) ([]StoneStep, error) {
	var steps []StoneStep
	cur := installed
	for i := 0; i <= len(history); i++ {
		step, err := NextStone(cur, floor, history, releases)
		if err != nil {
			return nil, err
		}
		if step == nil {
			return steps, nil
		}
		steps = append(steps, *step)
		cur = step.Reach
	}
	return nil, fmt.Errorf("installed release %s is still below this box's install floor %s after %d stepping stones", installed, floor, len(steps))
}

// stoneReach is the newest published chart whose min-box the stone box meets.
func stoneReach(stone string, releases []release.Published) (string, error) {
	own, err := semver.NewVersion(strings.TrimSpace(stone))
	if err != nil {
		return "", fmt.Errorf("stepping-stone box %q is not a version: %v", stone, err)
	}
	var best *semver.Version
	bestVersion := ""
	for _, r := range releases {
		v, err := semver.NewVersion(strings.TrimSpace(r.Version))
		if err != nil || v.Prerelease() != "" {
			continue
		}
		minBox := strings.TrimSpace(r.MinBox)
		if minBox != "" {
			m, err := semver.NewVersion(minBox)
			if err != nil {
				return "", fmt.Errorf("release %s: annotation %s %q is not a version: %v",
					r.Version, release.MinBoxAnnotation, minBox, err)
			}
			if own.LessThan(m) {
				continue
			}
		}
		if best == nil || v.GreaterThan(best) {
			best, bestVersion = v, r.Version
		}
	}
	if best == nil {
		return "", fmt.Errorf("stepping-stone box %s meets %s for no published chart release", stone, release.MinBoxAnnotation)
	}
	return bestVersion, nil
}
