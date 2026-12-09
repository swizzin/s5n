// Package nzbconf writes the settings the chart owns into NZBGet's nzbget.conf.
//
// The file is one flat list of `Name=Value` lines: NZBGet reads it line by line
// (daemon/extension/ScriptConfig.cpp:35-73 at v26.3), the last occurrence of a key
// winning, and its own save rewrites every line it understands. So this package
// edits values in place, keeps every other line byte for byte, and appends a key the
// file does not have.
package nzbconf

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Settings is everything the chart owns in nzbget.conf before the app starts.
//
// The paths are the data contract: DestDir is where a finished download is left for
// an Arr to import, InterDir where it is unpacked, and both are on /data so the
// import is a hardlink. MainDir is the config claim: the queue, the incoming nzbs,
// the scripts and the log follow it through ${MainDir} and are the app's state, not
// the person's downloads (SABnzbd keeps the same split).
type Settings struct {
	// AuthorizedIP is the list of addresses NZBGet lets in without a password, as
	// the app spells them: comma-separated, each an address or a mask.
	AuthorizedIP []string
	MainDir      string
	DestDir      string
	InterDir     string
	// Categories are the Arrs' categories, each left in a directory of its own
	// under DestDir, the same layout qBittorrent and SABnzbd use.
	Categories []string
}

// The keys this package owns, as NZBGet spells them (daemon/main/Options.cpp at
// v26.3: InitDefaults and InitCategories).
const (
	keyMainDir      = "MainDir"
	keyDestDir      = "DestDir"
	keyInterDir     = "InterDir"
	keyAuthorizedIP = "AuthorizedIP"
	keyUsername     = "ControlUsername"
	keyPassword     = "ControlPassword"
	categoryName    = "Category%d.Name"
	categoryDestDir = "Category%d.DestDir"
)

// Seal ensures nzbget.conf holds the settings the chart owns, and reports whether
// anything changed.
//
// The file must already exist: the image's entrypoint writes it from its own
// template on first start (apps/nzbget/entrypoint.sh:5-26 at 26.3.0), and a file
// this package invented would lack the web UI's directory and the unpacker's path.
// An empty or absent file is refused for that reason.
func Seal(existing []byte, s Settings) (out []byte, changed bool, err error) {
	f, err := Parse(existing)
	if err != nil {
		return existing, false, err
	}
	if len(f.lines) == 0 {
		return existing, false, fmt.Errorf("the file is empty; the image's entrypoint writes nzbget.conf before this runs")
	}
	differs := false
	set := func(key, value string) error {
		cur, ok := f.Get(key)
		if ok && cur == value {
			return nil
		}
		differs = true
		return f.Set(key, value)
	}
	for _, item := range []struct{ key, value string }{
		{keyMainDir, s.MainDir},
		{keyDestDir, s.DestDir},
		{keyInterDir, s.InterDir},
		{keyAuthorizedIP, strings.Join(s.AuthorizedIP, ",")},
		// The edge is the only login: the image's template carries a username and a
		// password (ControlUsername=nzbget, ControlPassword=tegbzn6789), and its
		// entrypoint empties them only when it also writes the file.
		{keyUsername, ""},
		{keyPassword, ""},
	} {
		if err := set(item.key, item.value); err != nil {
			return existing, false, err
		}
	}
	catChanged, err := f.ensureCategories(s.Categories)
	if err != nil {
		return existing, false, err
	}
	if !differs && !catChanged {
		return existing, false, nil
	}
	return f.Bytes(), true, nil
}

func (f *File) ensureCategories(names []string) (bool, error) {
	changed := false
	for _, name := range names {
		ok, err := f.ensureCategory(name)
		if err != nil {
			return false, err
		}
		changed = changed || ok
	}
	return changed, nil
}

// ensureCategory leaves one category in a directory of its own. The app matches a
// category name without case (daemon/main/Options.cpp:104-117 at v26.3), so a name
// the file already carries is the same category and only its directory is set;
// otherwise it is appended at the first number the app's scan reaches.
func (f *File) ensureCategory(name string) (bool, error) {
	index, found := f.findCategory(name)
	if !found {
		index = f.firstFreeCategory()
		if err := f.setCategoryKey(index, categoryName, name); err != nil {
			return false, err
		}
		if err := f.setCategoryKey(index, categoryDestDir, name); err != nil {
			return false, err
		}
		return true, nil
	}
	// The same category by the app's rule, but the Arr's own test compares the name
	// exactly (Download/Clients/Nzbget/Nzbget.cs at v5.0.0.3041): the image ships
	// Movies and Music, and an Arr's "movies" fails against them until the name is
	// the Arr's spelling too.
	changed := false
	nameKey := fmt.Sprintf(categoryName, index)
	if cur, _ := f.Get(nameKey); cur != name {
		if err := f.Set(nameKey, name); err != nil {
			return false, err
		}
		changed = true
	}
	key := fmt.Sprintf(categoryDestDir, index)
	if cur, ok := f.Get(key); ok && cur == name {
		return changed, nil
	}
	return true, f.Set(key, name)
}

// findCategory is the number of the category called name, if one is visible: the
// app stops reading at the first number with no keys at all, so a definition past
// a gap is one it never sees.
func (f *File) findCategory(name string) (int, bool) {
	for i := 1; ; i++ {
		any, defined := false, ""
		for _, key := range f.keysWithPrefix(fmt.Sprintf("Category%d.", i)) {
			any = true
			if strings.EqualFold(key, fmt.Sprintf(categoryName, i)) {
				defined, _ = f.Get(key)
			}
		}
		if !any {
			return 0, false
		}
		if strings.EqualFold(defined, name) {
			return i, true
		}
	}
}

// firstFreeCategory is the first number the app's own scan would stop at.
func (f *File) firstFreeCategory() int {
	for i := 1; ; i++ {
		if len(f.keysWithPrefix(fmt.Sprintf("Category%d.", i))) == 0 {
			return i
		}
	}
}

func (f *File) setCategoryKey(index int, format, value string) error {
	return f.Set(fmt.Sprintf(format, index), value)
}

// keysWithPrefix lists the keys whose name starts with prefix, in file order,
// without case.
func (f *File) keysWithPrefix(prefix string) []string {
	var out []string
	for _, l := range f.lines {
		if l.key != "" && len(l.key) >= len(prefix) && strings.EqualFold(l.key[:len(prefix)], prefix) {
			out = append(out, l.key)
		}
	}
	return out
}

// line is one line of the file: what it said, and where its value sits when it is
// a key line.
type line struct {
	raw   string // the line without its newline
	eol   string // "\n" or "\r\n" as it was, "" for a last line without one
	key   string // "" for a blank line, a comment or anything else the app skips
	value string // everything after the '=' with trailing spaces removed
}

// File is a parsed nzbget.conf.
type File struct {
	lines []line
}

// Parse splits the file into lines. A line the app does not read as an option -- a
// comment, a blank line, a line with no '=' -- is kept exactly and carries no key.
func Parse(data []byte) (*File, error) {
	f := &File{}
	if len(data) == 0 {
		return f, nil
	}
	for start := 0; start < len(data); {
		rel := bytes.IndexByte(data[start:], '\n')
		end := len(data)
		eol := ""
		if rel >= 0 {
			end = start + rel
			eol = "\n"
		}
		raw := string(data[start:end])
		if strings.HasSuffix(raw, "\r") {
			raw, eol = raw[:len(raw)-1], "\r\n"
		}
		f.lines = append(f.lines, readLine(raw, eol))
		if rel < 0 {
			break
		}
		start = end + 1
	}
	return f, nil
}

func readLine(raw, eol string) line {
	l := line{raw: raw, eol: eol}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
		return l
	}
	eq := strings.IndexByte(raw, '=')
	if eq <= 0 {
		return l
	}
	l.key = raw[:eq]
	l.value = strings.TrimRight(raw[eq+1:], " \t")
	return l
}

// Get returns one key's value. The last occurrence wins, as it does in the app: it
// sets each option as it reads the file.
func (f *File) Get(key string) (string, bool) {
	for i := len(f.lines) - 1; i >= 0; i-- {
		if f.lines[i].key != "" && strings.EqualFold(f.lines[i].key, key) {
			return f.lines[i].value, true
		}
	}
	return "", false
}

// Keys lists every key the file carries, in file order and with duplicates.
func (f *File) Keys() []string {
	var out []string
	for _, l := range f.lines {
		if l.key != "" {
			out = append(out, l.key)
		}
	}
	return out
}

// Set writes one key. The last occurrence is the one edited, because that is the
// one the app reads; a key the file lacks is appended, where the app's own save
// puts a new option.
func (f *File) Set(key, value string) error {
	for i := len(f.lines) - 1; i >= 0; i-- {
		l := &f.lines[i]
		if l.key == "" || !strings.EqualFold(l.key, key) {
			continue
		}
		l.value = value
		l.raw = l.raw[:strings.IndexByte(l.raw, '=')+1] + value
		return nil
	}
	if len(f.lines) > 0 && f.lines[len(f.lines)-1].eol == "" {
		f.lines[len(f.lines)-1].eol = "\n"
	}
	f.lines = append(f.lines, line{raw: key + "=" + value, eol: "\n", key: key, value: value})
	return nil
}

// Bytes renders the file.
func (f *File) Bytes() []byte {
	var b strings.Builder
	for _, l := range f.lines {
		b.WriteString(l.raw)
		b.WriteString(l.eol)
	}
	return []byte(b.String())
}

// CategoryIndexes lists the numbers of the categories the app reads, stopping where
// its own scan does: at the first number with no keys under it.
func (f *File) CategoryIndexes() []int {
	var out []int
	for i := 1; ; i++ {
		if len(f.keysWithPrefix(fmt.Sprintf("Category%d.", i))) == 0 {
			return out
		}
		out = append(out, i)
	}
}

// CategoryKey returns the key that holds one category's name or directory.
func CategoryKey(index int, field string) string {
	return fmt.Sprintf("Category%d.%s", index, field)
}

// CategoryIndex parses the number in a category key, reporting whether the key is
// one.
func CategoryIndex(key string) (int, bool) {
	if !strings.HasPrefix(strings.ToLower(key), "category") {
		return 0, false
	}
	rest := key[len("category"):]
	dot := strings.IndexByte(rest, '.')
	if dot < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(rest[:dot])
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}
