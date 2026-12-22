// Package plan is the file `box migrate` writes: what each app was called, where
// its config came from, and how the paths it stored translate. The table is per
// app because each app saw the same files under its own names.
package plan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Version is the plan version this box writes and the only newer shape it
// understands. A version 2 plan still reads: its one data root becomes a
// one-entry list.
const Version = 3

// Plan is the whole file.
type Plan struct {
	Version int `yaml:"version"`
	// Source is the install the plan was read from; absent for a hand-written
	// plan.
	Source *Source `yaml:"source,omitempty"`
	// Data are the host roots box adopts where they are. The first with no Mount
	// is the primary root at /data; every other is an extra mount at
	// /data/<mount>. Absent, apply touches no data.
	Data []Data `yaml:"data,omitempty"`
	// HomeMoves are the same-filesystem renames out of the single owner's home into
	// the primary data root, performed at cutover before apps start.
	HomeMoves []HomeMove `yaml:"homeMoves,omitempty"`
	// Domain is the DNS name discovery read off the source, the run's default
	// answer; empty when the source could not say and the run asks.
	Domain string `yaml:"domain,omitempty"`
	// Apps is keyed by box's instance name.
	Apps map[string]App `yaml:"apps"`
	// Hosts classifies every non-localhost address one app stored for another;
	// localhost addresses are resolved through Apps' ports.
	Hosts []HostRule `yaml:"hosts,omitempty"`
	// Outside are the source's workloads that are not catalog apps and the
	// containers of a migrated app's pod the chart's pod does not carry, as
	// <namespace>/<name>[/<container>]. migrate never touches them; they are
	// listed so the operator knows what has to come back by hand.
	Outside []string `yaml:"outside,omitempty"`
}

// App is one app as the source named it and as box will name it. The key it is
// filed under in Plan.Apps is box's instance name, which is what the chart
// calls the pod and what every caller passes to Rewrite.
type App struct {
	// Kind is the platform the app ran on; one plan can hold apps from
	// several.
	Kind string `yaml:"kind"`
	// Source is the name the app had in the install being migrated.
	Source string `yaml:"source"`
	// Image is informational: the chart's variant is what runs, since admission
	// is the guard on what a pod may run.
	Image   string `yaml:"image,omitempty"`
	Version string `yaml:"version,omitempty"`
	// Variant is the blessed variant that image already is, empty when it is
	// none and the chart's default runs.
	Variant string `yaml:"variant,omitempty"`
	// Config is the directory the app's config is copied from; migrate never
	// writes it.
	Config string `yaml:"config"`
	// Home is where the source's image kept its home, as the container saw it:
	// the directory a stored path beginning ~ is relative to. Empty when
	// discovery could not tell.
	Home string `yaml:"home,omitempty"`
	// HomeHost is Home on the host the source ran on, which apply renames a
	// folder out of. Empty unless the home is a host directory.
	HomeHost string `yaml:"homeHost,omitempty"`
	// Namespace is the source namespace, which a Service's short name in this
	// app's config resolves against.
	Namespace string `yaml:"namespace,omitempty"`
	// Ports are the ports this app listened on in the source; a localhost
	// address another app stored resolves to this app by its port.
	Ports []int `yaml:"ports,omitempty"`
	// Category is the /data/media directory this instance's library lives in,
	// as the chart's values name it; empty for an app with no library.
	Category string `yaml:"category,omitempty"`
	// DownloadCategory is the qBittorrent category the source's client named
	// (`4K/TV`), kept because the torrents are already there and box never
	// moves them. Empty means box's own category.
	DownloadCategory string `yaml:"downloadCategory,omitempty"`
	// MediaServer is the one server a Seerr was set up against in the source,
	// plex or jellyfin, read from its settings: the config it carries signs in
	// to that server, so the instance is that server's. Empty for every other
	// app, and for a Seerr nobody set up.
	MediaServer string `yaml:"mediaServer,omitempty"`
	// Carry is how much of the config directory the snapshot took: CarryFull,
	// CarryReference for the tree it left on the source host, or CarryMinimal
	// for the state the app cannot rebuild (a media server).
	Carry string `yaml:"carry,omitempty"`
	// Bulk is what a snapshot left on the host it read, for CarryReference: the
	// tree apply copies from there. Absent for every other carry.
	Bulk *Reference `yaml:"bulk,omitempty"`
	// Paths are this app's path rules.
	Paths []PathRule `yaml:"paths"`
}

// The three ways a snapshot can carry an app whose config is more than its state,
// for App.Carry.
const (
	// CarryFull is all of it, less what the app rebuilds.
	CarryFull = "full"
	// CarryMinimal is the state the app cannot rebuild: settings and databases,
	// not the library it built from the media.
	CarryMinimal = "minimal"
	// CarryReference is the state here and the tree left at Reference.Path, on a
	// source host the snapshot proves is this one: a same-host migration copies
	// the bulk instead of carrying it through two files.
	CarryReference = "reference"
)

// Reference is a tree a snapshot did not carry: where it was, and what it was.
// apply copies it from there when the path is still that tree on this host, and
// carries the state alone when it is not.
type Reference struct {
	// Path is the app's config directory on the host the snapshot was read on.
	Path string `yaml:"path"`
	// Bytes and Files are what the tree takes, from a walk that read nothing.
	Bytes int64 `yaml:"bytes"`
	Files int64 `yaml:"files"`
	// Fingerprint is the tree's identity: one digest per entry over its relative
	// path, size and modification time, which apply re-walks to tell a stale
	// directory from the one recorded.
	Fingerprint string `yaml:"fingerprint"`
}

// PathRule maps one directory the app saw to the directory it will see.
type PathRule struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
	// Why is one line saying why discovery settled this mapping, required when
	// the rule is a default.
	Why string `yaml:"why,omitempty"`
	// Default says discovery chose this rule and the operator has not confirmed
	// it.
	Default bool `yaml:"default,omitempty"`
}

// Load reads and checks a plan file.
func Load(name string) (*Plan, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("read plan: %w", err)
	}
	p, err := Parse(data)
	if err != nil {
		var perr *Error
		if errors.As(err, &perr) {
			perr.Path = name
		}
		return nil, err
	}
	return p, nil
}

// Parse reads and checks a plan. Unknown keys are refused: a misspelled key
// would otherwise be a rule that silently does nothing.
func Parse(data []byte) (*Plan, error) { return ParseWithBox(data, "") }

// ParseWithBox reads and checks a plan written by box at the given version. The
// version is only used to name the writing box when the plan is newer.
func ParseWithBox(data []byte, box string) (*Plan, error) {
	raw, err := parseRaw(data)
	if err != nil {
		return nil, err
	}
	p := &Plan{
		Version:   raw.Version,
		Source:    raw.Source,
		Domain:    raw.Domain,
		Apps:      raw.Apps,
		Hosts:     raw.Hosts,
		Outside:   raw.Outside,
		HomeMoves: raw.HomeMoves,
	}
	if raw.Data.Kind != 0 {
		switch raw.Version {
		case 2:
			if raw.Data.Kind == yaml.ScalarNode && raw.Data.Tag == "!!null" {
				// A version 2 plan could leave `data:` empty or null for no data root.
				break
			}
			if raw.Data.Kind != yaml.MappingNode {
				return nil, &Error{Problems: []string{"data: version 2 writes one data root, and this is not a mapping"}}
			}
			var d Data
			if err := decodeStrict(&raw.Data, &d); err != nil {
				return nil, &Error{Problems: []string{err.Error()}}
			}
			p.Data = []Data{d}
		case Version:
			if raw.Data.Kind != yaml.SequenceNode {
				return nil, &Error{Problems: []string{"data: version 3 writes a list of roots"}}
			}
			if err := decodeStrict(&raw.Data, &p.Data); err != nil {
				return nil, &Error{Problems: []string{err.Error()}}
			}
		}
	}
	if p.Version == 2 {
		p.Version = Version
	}
	if problems := p.check(box); len(problems) > 0 {
		return nil, &Error{Problems: problems}
	}
	return p, nil
}

// planFile is the plan as YAML holds it: data is a node because version 2 wrote
// one object and version 3 writes a list.
type planFile struct {
	Version   int            `yaml:"version"`
	Source    *Source        `yaml:"source,omitempty"`
	Data      yaml.Node      `yaml:"data,omitempty"`
	Domain    string         `yaml:"domain,omitempty"`
	HomeMoves []HomeMove     `yaml:"homeMoves,omitempty"`
	Apps      map[string]App `yaml:"apps"`
	Hosts     []HostRule     `yaml:"hosts,omitempty"`
	Outside   []string       `yaml:"outside,omitempty"`
}

// parseRaw reads the file once with unknown keys refused.
func parseRaw(data []byte) (*planFile, error) {
	var raw planFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &Error{Problems: []string{"is empty; a plan names the apps to migrate"}}
		}
		return nil, &Error{Problems: []string{err.Error()}}
	}
	// A second document would be silently ignored, so refuse it.
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, &Error{Problems: []string{"has more than one YAML document"}}
	}
	return &raw, nil
}

// decodeStrict decodes one node with unknown keys refused.
func decodeStrict(node *yaml.Node, out any) error {
	raw, err := yaml.Marshal(node)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	return dec.Decode(out)
}

// PrimaryData is the one data entry without a mount, when the plan has one.
func (p *Plan) PrimaryData() *Data {
	for i := range p.Data {
		if p.Data[i].Mount == "" {
			return &p.Data[i]
		}
	}
	return nil
}

// check enforces what a rule has to be for Rewrite to be total, normalising
// every path it accepts. Problems come back together: an operator fixes the file
// once.
func (p *Plan) check(box string) []string {
	var problems []string
	if problem := versionProblem(p.Version, box); problem != "" {
		problems = append(problems, problem)
	}
	problems = append(problems, p.checkSource()...)
	for _, name := range p.appNames() {
		app := p.Apps[name]
		problems = append(problems, checkApp(name, app)...)
		seen := make(map[string]bool, len(app.Paths))
		for i := range app.Paths {
			r := &app.Paths[i]
			at := fmt.Sprintf("apps.%s paths[%d]", name, i)
			// Both sides are absolute: a relative one could mean either side of
			// the mount.
			if !path.IsAbs(r.From) {
				problems = append(problems, fmt.Sprintf("apps.%s: from %q is not an absolute path", name, r.From))
			}
			if !path.IsAbs(r.To) {
				problems = append(problems, fmt.Sprintf("apps.%s: to %q is not an absolute path", name, r.To))
			}
			// Clean first: two rules for /downloads/ would leave the winner to
			// the order of the list.
			r.From, r.To = path.Clean(r.From), path.Clean(r.To)
			if path.IsAbs(r.From) {
				if seen[r.From] {
					problems = append(problems, fmt.Sprintf("apps.%s: from %q appears twice", name, r.From))
				}
				seen[r.From] = true
			}
			problems = append(problems, whyProblems(at, r.Why, r.Default)...)
		}
		for _, port := range app.Ports {
			if port < 1 || port > 65535 {
				problems = append(problems, fmt.Sprintf("apps.%s: port %d is not a port", name, port))
			}
		}
		p.Apps[name] = app
	}
	for _, o := range p.Outside {
		parts := strings.Split(o, "/")
		// A workload, or one container of one: a sidecar the chart's pod does
		// not carry.
		if len(parts) < 2 || len(parts) > 3 || parts[0] == "" || parts[1] == "" || (len(parts) == 3 && parts[2] == "") {
			problems = append(problems, fmt.Sprintf("outside: %q is not <namespace>/<name> or <namespace>/<name>/<container>", o))
		}
	}
	problems = append(problems, p.checkData()...)
	problems = append(problems, p.checkHomeMoves()...)
	problems = append(problems, p.checkHosts()...)
	problems = append(problems, p.checkDomain()...)
	return problems
}

// versionProblem refuses a plan of another shape and says which way to go.
func versionProblem(version int, box string) string {
	if version == Version {
		return ""
	}
	problem := fmt.Sprintf("version %d: this box reads version %d", version, Version)
	if version < Version {
		return problem + "; an older version is from an older box, so re-run `box migrate discover`"
	}
	if box != "" {
		return problem + fmt.Sprintf("; the plan is from a newer box (%s), so update box with `box update`", box)
	}
	return problem + "; the plan is from a newer box, so update box with `box update`"
}

// appNames is every app in the plan, sorted, so a refusal reads the same way
// twice.
func (p *Plan) appNames() []string {
	names := make([]string, 0, len(p.Apps))
	for name := range p.Apps {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Rewrite maps one stored path through the named app's table. The longest From
// wins and only whole segments match (/downloads2 is not under /downloads). A
// relative path comes back unchanged and true; an absolute one no rule covers,
// unchanged and false -- a gap the caller collects.
func (p *Plan) Rewrite(appName, stored string) (string, bool) {
	if !path.IsAbs(stored) {
		return stored, true
	}
	best := -1
	var to, rest string
	for _, r := range p.Apps[appName].Paths {
		if tail, ok := trimDir(stored, r.From); ok && len(r.From) > best {
			best, to, rest = len(r.From), r.To, tail
		}
	}
	if best < 0 {
		return stored, false
	}
	return join(to, rest), true
}

// ExpandHome is a stored path that begins ~ or ~/ as the source home joined with
// the rest, and ok is false when the path begins ~ and no home is known: a home
// box invents is a different directory. Syncthing writes a folder it keeps in its
// home that way (lib/fs/util.go:21 at v2.1.7 expands it the same way).
func ExpandHome(home, stored string) (string, bool) {
	if stored != "~" && !strings.HasPrefix(stored, "~/") {
		return stored, true
	}
	if home == "" {
		return stored, false
	}
	if stored == "~" {
		return home, true
	}
	return join(home, stored[1:]), true
}

// trimDir returns what stored has after dir, when dir covers it whole: either
// the same path, or a prefix that ends at a segment boundary.
func trimDir(stored, dir string) (string, bool) {
	if dir == "/" {
		if stored == "/" {
			return "", true
		}
		return stored, true
	}
	if stored == dir {
		return "", true
	}
	if strings.HasPrefix(stored, dir+"/") {
		return stored[len(dir):], true
	}
	return "", false
}

// join appends what is left of a path to the directory it now sits under,
// without doubling the separator when that directory is the filesystem root.
func join(to, rest string) string {
	if to == "/" {
		return "/" + strings.TrimPrefix(rest, "/")
	}
	return to + rest
}
