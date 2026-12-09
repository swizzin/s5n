package plan

import (
	"fmt"
	"path"
	"strings"
)

// The directories box's data contract names under the data root (see
// charts/s5n/values.yaml, "The data contract").
const (
	DownloadsDir = "downloads"
	MediaDir     = "media"
)

// Data is where the source kept its downloads and media, adopted where it is:
// hardlinks survive only a rename, so the root becomes box's data path and the
// directories under it are renamed to the contract's names. `folders` maps each
// library directory onto the category an instance's media lives in; downloads
// are never renamed. See docs/box.md "migrate" for the full shape.
//
// Downloads and Media are each optional: a source with no download client has
// nothing to download into, and one that mounts no library has none to adopt, so
// a plan may name one, or neither, and adopts the root alone.
type Data struct {
	// Root is the host directory that becomes the seedbox's data path.
	Root string `yaml:"root"`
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

// checkData enforces that the renames are plain, single-segment and cannot
// collide.
func (p *Plan) checkData() []string {
	d := p.Data
	if d == nil {
		return nil
	}
	var problems []string
	if !path.IsAbs(d.Root) {
		problems = append(problems, fmt.Sprintf("data: root %q is not an absolute path", d.Root))
	} else {
		d.Root = path.Clean(d.Root)
		if d.Root == "/" {
			problems = append(problems, "data: root is /; name the directory that holds the downloads and the media")
		}
	}
	for _, f := range []struct{ key, val string }{{"downloads", d.Downloads}, {"media", d.Media}} {
		switch {
		case f.val == "":
			// Optional: a source with no download client, or no library, has
			// nothing to name for that one.
		case f.val == "." || f.val == ".." || strings.Contains(f.val, "/"):
			problems = append(problems, fmt.Sprintf("data: %s %q must be one directory directly under root", f.key, f.val))
		}
	}
	if d.Downloads != "" && d.Downloads == d.Media {
		problems = append(problems, fmt.Sprintf("data: downloads and media are both %q", d.Downloads))
	}
	// Otherwise the first rename lands on the second's source.
	if d.Downloads != "" && d.Media != "" && (d.Downloads == MediaDir || d.Media == DownloadsDir) {
		problems = append(problems, "data: downloads and media are swapped relative to box's names; rename one by hand first")
	}
	return append(problems, p.checkFolders()...)
}

// checkFolders enforces one entry per source directory and per category, and a
// category an app actually has: two sources becoming one category would have the
// second land on the first, and an unused category is never mounted or wired.
func (p *Plan) checkFolders() []string {
	d := p.Data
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
