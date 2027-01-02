// Package seedbox owns the two files that define one seedbox: the root-owned grant
// in /etc/s5n/seedboxes/<user>.yaml and the user-owned values file in
// ~<user>/.config/s5n/values.yaml.
//
// The split is not a convenience: a user's values file is applied with root's
// power, so one storage.data.path pointing at someone else's downloads would end
// the isolation between boxes. The grant holds every key that decides what a box
// can reach, values holds what a user may tune, the grant wins, and a grant key in
// values is an error: "I set it and nothing happened" is how somebody discovers a
// security boundary by accident.
//
// Nothing here regenerates a file: Load reads what is on disk, Merge combines the
// two documents, and Editor changes the smallest byte range, so a hand edit, a
// comment and an odd indent all survive a box command.
package seedbox

import (
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/homelink"
	"github.com/swizzin/s5n/internal/hostroot"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
)

// GrantDir holds one grant per user, root-owned and root-written (docs/box.md,
// "Two files per seedbox").
const GrantDir = hostroot.SeedboxDir

const maxDoc = 1 << 20

type Files struct {
	Grant  string
	Values string
}

// Doc is one parsed YAML document plus the bytes it came from: every edit is a
// splice against those bytes, not a re-render.
type Doc struct {
	Path string // the file the document came from, for error messages
	Src  []byte // the exact bytes on disk
	// Exists is false when the file is absent: normal for a values file, never
	// for a grant.
	Exists bool

	root *yaml.Node
	data map[string]any
	mode fs.FileMode // permission bits to keep on write
}

// Seedbox is a user's grant and values documents, loaded from disk.
type Seedbox struct {
	Grant  *Doc
	Values *Doc
	// Groups maps every app the chart's catalog names to its group. A grant's
	// `allow` names apps and groups, and only the chart knows the groups, so the
	// caller sets this from the release it applies before Merge.
	Groups AppGroups
}

// New returns a seedbox whose files may not exist yet: `box configure` writes a grant
// that was never there, and a file already on disk is read with Load.
func New(grantPath, valuesPath string) *Seedbox {
	return &Seedbox{Grant: newDoc(grantPath), Values: newDoc(valuesPath)}
}

func newDoc(path string) *Doc {
	return &Doc{Path: path, data: map[string]any{}, mode: 0o600}
}

// LoadValues reads a values file on its own, for a host whose grant is not
// written yet: the user's tuning (and tls.issuer) may already be there.
func LoadValues(valuesPath string) (*Doc, error) {
	return loadDoc(valuesPath, false, false)
}

// Load reads a seedbox's two files. The grant must exist and have the current
// shape: an old grant is refused before values are read or any flow uses it. A
// missing values file is an empty document.
func Load(grantPath, valuesPath string) (*Seedbox, error) {
	grant, err := loadDoc(grantPath, true, false)
	if err != nil {
		return nil, err
	}
	s := &Seedbox{Grant: grant}
	if err := s.validateGrant(); err != nil {
		return nil, err
	}
	values, err := loadDoc(valuesPath, false, true)
	if err != nil {
		return nil, err
	}
	s.Values = values
	return s, nil
}

func ReadFile(path string) ([]byte, fs.FileMode, error) {
	target, ok, err := ownerFor(path)
	if err != nil {
		return nil, 0, err
	}
	if ok {
		return homelink.Read(target.anchor, target.rel, target.uid, target.gid, maxDoc)
	}
	return safefs.ReadFile(path, maxDoc)
}

func loadDoc(path string, required, checkMissing bool) (*Doc, error) {
	if path == "" {
		if required {
			return nil, errors.New("no grant path: a seedbox cannot exist without a grant")
		}
		return &Doc{data: map[string]any{}, mode: 0o600}, nil
	}
	src, mode, err := ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if required {
				return nil, fmt.Errorf("seedbox grant %s does not exist: root creates it with box configure", path)
			}
			if checkMissing && shouldHaveSettingsFile(path) {
				return nil, settingsMissingError(path)
			}
			return &Doc{Path: path, data: map[string]any{}, mode: 0o600}, nil
		}
		if errors.Is(err, fs.ErrPermission) {
			// The grant is root's, so a run without sudo hears what to do rather
			// than the kernel's word for it; the command that hit it names itself.
			return nil, &RootFileError{Path: path, Err: err}
		}
		return nil, err
	}
	d, err := parseDoc(path, src)
	if err != nil {
		return nil, err
	}
	d.mode = mode.Perm()
	return d, nil
}

// RootFileError is a read of root's own file by a run that is not root: the path,
// and the refusal under it. The command that hit it says which command has to be run
// with sudo, since a library cannot know what a person typed.
type RootFileError struct {
	Path string
	Err  error
}

func (e *RootFileError) Error() string {
	return e.Path + " is root's file: read it with sudo"
}

func (e *RootFileError) Unwrap() error { return e.Err }

// parseDoc parses one file. It runs again after every edit, so an edit that
// would not parse is refused before it reaches the disk.
func parseDoc(path string, src []byte) (*Doc, error) {
	d := &Doc{Path: path, Src: src, Exists: true, data: map[string]any{}, mode: 0o600}
	if len(strings.TrimSpace(string(src))) == 0 {
		return d, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, fmt.Errorf("%s: %s", path, say.PrintableLines(err.Error()))
	}
	var root *yaml.Node
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 {
		root = doc.Content[0]
	}
	if root == nil {
		return d, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s:%d: the file must be a mapping of keys, not a %s", path, root.Line, kindName(root))
	}
	m, err := fromNode(root)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	d.root = root
	d.data = m.(map[string]any)
	return d, nil
}

// Map returns a copy of the document's data.
func (d *Doc) Map() map[string]any { return cloneMap(d.data) }

// fromNode converts a YAML node tree into the JSON-shaped values a chart takes.
// It is stricter than yaml.Unmarshal into interface{}: a timestamp stays the text
// the author wrote (yaml would turn `2020-01-01` into a time.Time and
// re-marshal it differently), and anything box cannot safely round-trip is an
// error.
func fromNode(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind != yaml.ScalarNode || (k.Tag != "!!str" && k.Tag != "") {
				return nil, fmt.Errorf("line %d: mapping keys must be plain strings", k.Line)
			}
			if k.Value == "<<" {
				return nil, fmt.Errorf("line %d: YAML merge keys (<<) are not supported here; write the keys out", k.Line)
			}
			if _, dup := m[k.Value]; dup {
				return nil, fmt.Errorf("line %d: %s is set twice", k.Line, say.Printable(k.Value))
			}
			val, err := fromNode(v)
			if err != nil {
				return nil, err
			}
			m[k.Value] = val
		}
		return m, nil
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			v, err := fromNode(c)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.ScalarNode:
		return scalarValue(n)
	case yaml.AliasNode:
		return nil, fmt.Errorf("line %d: YAML anchors and aliases are not supported here; write the value out", n.Line)
	}
	return nil, fmt.Errorf("line %d: unsupported YAML node", n.Line)
}

func scalarValue(n *yaml.Node) (any, error) {
	if n.Tag == "!!timestamp" {
		// A date is a string to the chart; re-encoding a time.Time rewrites it.
		return n.Value, nil
	}
	if n.Tag == "!!binary" {
		return nil, fmt.Errorf("line %d: binary values are not valid chart values", n.Line)
	}
	var v any
	if err := n.Decode(&v); err != nil {
		return nil, fmt.Errorf("line %d: %s", n.Line, say.PrintableLines(err.Error()))
	}
	switch x := v.(type) {
	case nil, string, bool, int, int64, float64:
		return x, nil
	case uint64:
		return x, nil
	case time.Time:
		return n.Value, nil
	}
	return nil, fmt.Errorf("line %d: unsupported value %T", n.Line, v)
}

func kindName(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "mapping"
	case yaml.SequenceNode:
		return "list"
	case yaml.ScalarNode:
		return "single value"
	}
	return "node"
}

// Step is one segment of a values path: a mapping key, or a list index.
type Step struct {
	Key     string
	Index   int
	IsIndex bool
}

// Path is a values path such as apps.sonarr.instances[1].enabled: the name box
// shows, so a user can paste it back into their file.
type Path []Step

// ParsePath parses a dotted path with optional [n] list indices.
func ParsePath(s string) (Path, error) {
	if s == "" {
		return nil, errors.New("empty path")
	}
	var p Path
	for _, part := range strings.Split(s, ".") {
		if part == "" {
			return nil, fmt.Errorf("path %q has an empty segment", s)
		}
		name, idxs := part, ""
		if i := strings.IndexByte(part, '['); i >= 0 {
			name, idxs = part[:i], part[i:]
		}
		if name != "" {
			p = append(p, Step{Key: name})
		} else if idxs == "" {
			return nil, fmt.Errorf("path %q has an empty segment", s)
		}
		for idxs != "" {
			if idxs[0] != '[' {
				return nil, fmt.Errorf("path %q: expected [ after a key", s)
			}
			j := strings.IndexByte(idxs, ']')
			if j < 0 {
				return nil, fmt.Errorf("path %q: unclosed [", s)
			}
			n, err := strconv.Atoi(idxs[1:j])
			if err != nil || n < 0 {
				return nil, fmt.Errorf("path %q: %q is not a list index", s, idxs[1:j])
			}
			p = append(p, Step{Index: n, IsIndex: true})
			idxs = idxs[j+1:]
		}
	}
	if len(p) == 0 {
		return nil, fmt.Errorf("path %q names nothing", s)
	}
	return p, nil
}

func (p Path) String() string {
	var b strings.Builder
	for i, st := range p {
		if st.IsIndex {
			fmt.Fprintf(&b, "[%d]", st.Index)
			continue
		}
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(st.Key)
	}
	return b.String()
}

// Keys is the path with list indices dropped: grant rules are written against
// keys, because an owned instance is owned at whichever index it sits.
func (p Path) Keys() []string {
	out := make([]string, 0, len(p))
	for _, st := range p {
		if !st.IsIndex {
			out = append(out, st.Key)
		}
	}
	return out
}

// resolve walks as far into the document as the path goes. A depth below len(p)
// means the rest does not exist or runs into a value of the wrong shape, which is
// what Set turns into an insertion.
func resolve(root *yaml.Node, p Path) (cur, parent, key *yaml.Node, depth int) {
	cur = root
	for i, st := range p {
		if cur == nil {
			return nil, parent, key, i
		}
		if st.IsIndex {
			if cur.Kind != yaml.SequenceNode || st.Index < 0 || st.Index >= len(cur.Content) {
				return cur, parent, key, i
			}
			parent, key = cur, nil
			cur = cur.Content[st.Index]
			continue
		}
		if cur.Kind != yaml.MappingNode {
			return cur, parent, key, i
		}
		next := (*yaml.Node)(nil)
		var keyNode *yaml.Node
		for j := 0; j+1 < len(cur.Content); j += 2 {
			if cur.Content[j].Value == st.Key {
				keyNode, next = cur.Content[j], cur.Content[j+1]
				break
			}
		}
		if next == nil {
			return cur, parent, key, i
		}
		parent, key, cur = cur, keyNode, next
	}
	return cur, parent, key, len(p)
}

// lookup finds a dotted path in a document. It returns the value node and
// whether it exists.
func (d *Doc) lookup(path string) (*yaml.Node, bool, error) {
	p, err := ParsePath(path)
	if err != nil {
		return nil, false, err
	}
	n, _, _, depth := resolve(d.root, p)
	if depth != len(p) || n == nil {
		return nil, false, nil
	}
	return n, true, nil
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = cloneValue(x[i])
		}
		return out
	}
	return v
}
