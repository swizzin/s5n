package plan

import (
	"fmt"
	"path"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/seedbox"
)

// The directories box's data contract names under the data root (see
// charts/s5n/values.yaml, "The data contract").
const (
	DownloadsDir = "downloads"
	MediaDir     = "media"
)

// Data is one host directory box adopts where it is. A plan has one primary
// entry with no Mount, at /data, and zero or more extra entries with a Mount at
// /data/<mount>. Only the primary entry carries downloads, media and folders:
// hardlinks survive only a rename, so its root becomes box's data path and the
// directories under it are renamed to the contract's names. An extra entry's
// files stay where they are and the Arrs copy on import there.
type Data struct {
	// Root is the host directory that becomes a data root.
	Root string `yaml:"root"`
	// Mount is the grant mount an extra root lands under; empty on the primary
	// root, which is the grant's data path.
	Mount string `yaml:"mount,omitempty"`
	// Why is the line saying why the root is where it is; set when discovery
	// widened the primary root to hold paths the apps stored.
	Why string `yaml:"why,omitempty"`
	// Downloads is the directory under Root the source downloaded into, empty
	// when the source ran no download client.
	Downloads string `yaml:"downloads,omitempty"`
	// Media is the directory under Root the source kept its library in, empty
	// when the source mounted no library.
	Media string `yaml:"media,omitempty"`
	// Folders maps each library directory onto a category; one already named as
	// its category changes nothing.
	Folders []MediaFolder `yaml:"folders,omitempty"`
}

// SystemRoots are the top-level trees no data root may be.
var SystemRoots = []string{
	"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/proc", "/root",
	"/run", "/sbin", "/sys", "/usr", "/var", "/home",
}

// RootProblem refuses a root that is / or a system tree, naming the mv that
// moves one tree beside the other.
func RootProblem(root string) string {
	root = path.Clean(root)
	bad := root == "/"
	for _, sys := range SystemRoots {
		if root == sys {
			bad = true
		}
	}
	if !bad {
		return ""
	}
	if root == "/" {
		return "root is /; name the directory that holds the downloads and the media, or move one tree beside the other with mv (a rename on one filesystem is instant and keeps hardlinks), then run discover again"
	}
	return fmt.Sprintf("root %s is a system directory: move one tree beside the other with mv (a rename on one filesystem is instant and keeps hardlinks), then run discover again", root)
}

// MediaFolder is one library directory under Data.Media and the box category it
// becomes, both relative to the media directory and at most one '/' deep: a
// rename moves one directory, never a tree. To must be a category an app in the
// plan has, which is what the release, wiring and Plex expect.
type MediaFolder struct {
	// From is the directory as the source named it, relative to Data.Media.
	From string `yaml:"from"`
	// To is the category the directory becomes.
	To string `yaml:"to"`
	// Why is one line saying why discovery settled this mapping, required when
	// it is a default.
	Why string `yaml:"why,omitempty"`
	// Default says discovery chose this mapping, unconfirmed.
	Default bool `yaml:"default,omitempty"`
}

// Renames is what apply renames under Root, in a fixed order; a directory already
// named as the contract wants, and one the source did not have, is not listed.
func (d *Data) Renames() [][2]string {
	var out [][2]string
	for _, r := range [][2]string{{d.Downloads, DownloadsDir}, {d.Media, MediaDir}} {
		if r[0] == "" || r[0] == r[1] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// MediaRenames is the library renames inside the media directory, as the pairs a
// summary prints; an already-named directory is not listed. They happen after
// Renames, so both sides are under the contract name.
func (d *Data) MediaRenames() [][2]string {
	var out [][2]string
	for _, f := range d.Folders {
		if f.From == "" || f.From == f.To {
			continue
		}
		out = append(out, [2]string{f.From, f.To})
	}
	return out
}

// checkData enforces one primary entry, valid unique mounts, roots that are
// directories and not system trees, no root inside another, and renames that
// cannot collide.
func (p *Plan) checkData() []string {
	if len(p.Data) == 0 {
		return nil
	}
	problems, primary, _ := p.checkDataEntries()
	if primary < 0 {
		problems = append(problems, "data: exactly one data entry must have no mount, the primary root at /data")
	}
	problems = append(problems, p.checkNestedRoots()...)
	if primary >= 0 {
		problems = append(problems, checkPrimaryData(&p.Data[primary], primary)...)
	}
	return append(problems, p.checkFolders()...)
}

// checkDataEntries checks each entry's mount, primary count and root, returning
// the primary index and the mounts seen.
func (p *Plan) checkDataEntries() (problems []string, primary int, mounts map[string]bool) {
	primary = -1
	mounts = map[string]bool{}
	for i := range p.Data {
		d := &p.Data[i]
		at := fmt.Sprintf("data[%d]", i)
		if d.Mount == "" {
			if primary >= 0 {
				problems = append(problems, fmt.Sprintf("%s: a plan has exactly one primary data entry with no mount, and data[%d] is another", at, primary))
			} else {
				primary = i
			}
		} else {
			problems = append(problems, checkExtraEntry(d, at, mounts)...)
		}
		if !path.IsAbs(d.Root) {
			problems = append(problems, fmt.Sprintf("%s: root %q is not an absolute path", at, d.Root))
			continue
		}
		d.Root = path.Clean(d.Root)
		if problem := RootProblem(d.Root); problem != "" {
			problems = append(problems, at+": "+problem)
		} else if problem := homeguard.Problem(d.Root); problem != "" {
			problems = append(problems, at+": root "+d.Root+" "+problem)
		}
	}
	return problems, primary, mounts
}

// checkExtraEntry checks one extra mount entry: its name and that it carries no
// primary-only fields.
func checkExtraEntry(d *Data, at string, mounts map[string]bool) []string {
	var problems []string
	if mounts[d.Mount] {
		problems = append(problems, fmt.Sprintf("%s: mount %q appears twice", at, d.Mount))
	}
	mounts[d.Mount] = true
	if err := seedbox.ValidMountName(d.Mount); err != nil {
		problems = append(problems, fmt.Sprintf("%s: mount %q: %v", at, d.Mount, err))
	}
	if d.Downloads != "" {
		problems = append(problems, fmt.Sprintf("%s: %s is only on the primary data entry", at, DownloadsDir))
	}
	if d.Media != "" {
		problems = append(problems, fmt.Sprintf("%s: %s is only on the primary data entry", at, MediaDir))
	}
	if len(d.Folders) > 0 {
		problems = append(problems, fmt.Sprintf("%s: folders are only on the primary data entry", at))
	}
	return problems
}

// checkNestedRoots refuses equal roots and one root inside another.
func (p *Plan) checkNestedRoots() []string {
	var problems []string
	for i := range p.Data {
		for j := range p.Data {
			if i == j {
				continue
			}
			a, b := p.Data[i].Root, p.Data[j].Root
			if a == "" || b == "" || !path.IsAbs(a) || !path.IsAbs(b) {
				continue
			}
			switch {
			case a == b && i < j:
				problems = append(problems, fmt.Sprintf("data[%d]: root %q is also data[%d]'s root", i, a, j))
			case a != b && strings.HasPrefix(a, b+"/"):
				problems = append(problems, fmt.Sprintf("data[%d]: root %q is inside data[%d]'s root %q", i, a, j, b))
			}
		}
	}
	return problems
}

// checkPrimaryData checks the primary entry's downloads and media directories.
func checkPrimaryData(d *Data, primary int) []string {
	at := fmt.Sprintf("data[%d]", primary)
	var problems []string
	fields := []struct {
		key string
		val *string
	}{
		{DownloadsDir, &d.Downloads},
		{MediaDir, &d.Media},
	}
	for _, f := range fields {
		if *f.val == "" {
			continue
		}
		clean := path.Clean(*f.val)
		if path.IsAbs(*f.val) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			problems = append(problems, fmt.Sprintf("%s: %s %q must be a directory under root", at, f.key, *f.val))
			continue
		}
		*f.val = clean
	}
	if d.Downloads != "" && d.Downloads == d.Media {
		problems = append(problems, fmt.Sprintf("%s: downloads and media are both %q", at, d.Downloads))
	}
	if d.Downloads != "" && d.Media != "" && (d.Downloads == MediaDir || d.Media == DownloadsDir) {
		problems = append(problems, at+": downloads and media are swapped relative to box's names; rename one by hand first")
	}
	return problems
}

// checkFolders enforces one entry per source directory and per category, and a
// category an app actually has: two sources becoming one category would have the
// second land on the first, and an unused category is never mounted or wired.
func (p *Plan) checkFolders() []string {
	d := p.PrimaryData()
	if d == nil {
		return nil
	}
	var problems []string
	seenFrom := make(map[string]bool, len(d.Folders))
	seenTo := make(map[string]bool, len(d.Folders))
	for i := range d.Folders {
		f := &d.Folders[i]
		f.From, f.To = path.Clean(f.From), path.Clean(f.To)
		problems = append(problems, p.checkFolder(i, f, seenFrom, seenTo)...)
	}
	// A directory inside another is two renames that cannot both happen: the
	// outer move carries the inner, whose rename then names nothing.
	for i := range d.Folders {
		for j := range d.Folders {
			a, b := d.Folders[i].From, d.Folders[j].From
			if i == j || a == "" || b == "" || a == b {
				continue
			}
			if strings.HasPrefix(a, b+"/") {
				problems = append(problems, fmt.Sprintf("data.folders[%d]: from %q is inside data.folders[%d]'s %q, and both cannot be renamed", i, a, j, b))
			}
		}
	}
	return problems
}

// checkFolder checks one entry: both sides plain directories under the media
// directory, unique, and landing on a category the plan has.
func (p *Plan) checkFolder(i int, f *MediaFolder, seenFrom, seenTo map[string]bool) []string {
	at := fmt.Sprintf("data.folders[%d]", i)
	var problems []string
	for _, side := range []struct{ key, val string }{{"from", f.From}, {"to", f.To}} {
		switch {
		case side.val == "" || side.val == ".":
			problems = append(problems, fmt.Sprintf("%s: %s is missing; name the directory under the media directory", at, side.key))
		case path.IsAbs(side.val) || strings.HasPrefix(side.val, ".."):
			problems = append(problems, fmt.Sprintf("%s: %s %q must be a directory under the media directory", at, side.key, side.val))
		}
	}
	if f.From != "" {
		if seenFrom[f.From] {
			problems = append(problems, fmt.Sprintf("%s: from %q appears twice", at, f.From))
		}
		seenFrom[f.From] = true
	}
	if f.To != "" {
		if seenTo[f.To] {
			problems = append(problems, fmt.Sprintf("%s: two source directories become %q; one category is one directory", at, f.To))
		}
		seenTo[f.To] = true
		if !p.hasCategory(f.To) {
			problems = append(problems, fmt.Sprintf("%s: to %q is no app's category in this plan (it has %s), so nothing would be wired to it",
				at, f.To, orNone(p.categories())))
		}
	}
	return append(problems, whyProblems(at, f.Why, f.Default)...)
}

// hasCategory reports whether an app keeps its library in this category.
func (p *Plan) hasCategory(category string) bool {
	for _, app := range p.Apps {
		if app.Category == category {
			return true
		}
	}
	return false
}

// categories is every category the plan's apps have, in app order.
func (p *Plan) categories() []string {
	var out []string
	for _, name := range p.appNames() {
		if c := p.Apps[name].Category; c != "" {
			out = append(out, c)
		}
	}
	return out
}

// orNone renders a list, or the words for an empty one.
func orNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}
