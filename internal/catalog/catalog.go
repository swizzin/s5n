// Package catalog reads the chart's catalog manifest: what a seedbox can run, and
// the setup questions `box configure` asks for each app. It ships inside the chart, so
// adding an app is a chart change and box names no app of its own.
//
// The file is untrusted input to a process that may run as root, and a wrong entry
// is a prompt that writes to a key root did not mean to give away: Load refuses
// unknown fields, caps the size, requires one entry per `apps:` key, and every
// question key must be a leaf of values.schema.json and never a grant key.
//
// An entry also names the state an image upgrade can rewrite (`snapshot:`); those
// globs decide what a rollback deletes, so they are checked here against
// internal/snapshot's rule.
package catalog

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/admission"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/snapshot"
)

// FileName is the manifest inside a chart directory, next to values.yaml.
const FileName = "catalog.yaml"

// variantsFile is the chart's blessed image list, the file the repository check
// reads beside the manifest.
const variantsFile = "variants.yaml"

// MaxManifest bounds the manifest box will read: the real one is a few KB, and
// "read whatever this file says" needs a limit.
const MaxManifest = 256 << 10

// Kind is one kind of setup question. A new kind is the only catalog change that
// needs a box release.
type Kind string

const (
	// KindString is free text.
	KindString Kind = "string"
	// KindSecret is text that must not appear on screen or in an apply diff:
	// box reads it without echoing, and writes it only to the values file.
	KindSecret Kind = "secret"
	// KindBool is a yes/no answer.
	KindBool Kind = "bool"
	// KindTransient is a secret that outlives no file: asked after apply's
	// confirm, handed to that one apply, never written to values or the grant.
	// The Plex claim token is the case: it expires about four minutes after
	// issue, so it can only be supplied at install time.
	KindTransient Kind = "transient"
)

// Question is one setup question for an app.
type Question struct {
	// Key is the chart values path the answer is written to.
	Key string `yaml:"key"`
	// Prompt is the line box configure shows.
	Prompt string `yaml:"prompt"`
	// Help is one optional line under the prompt.
	Help string `yaml:"help,omitempty"`
	// Kind decides how the answer is asked and where it goes.
	Kind Kind `yaml:"kind"`
	// Default is the starting answer: a string for string, secret and
	// transient, a bool for bool. Nil means no default.
	Default any `yaml:"default,omitempty"`
	// Optional says an empty answer is allowed.
	Optional bool `yaml:"optional,omitempty"`
}

// Transient reports whether the answer must not be written to a file.
func (q Question) Transient() bool { return q.Kind == KindTransient }

// Exposure is how the chart serves an app through the seedbox's Gateway: under
// a path on the box's own host name, or at a host of its own.
type Exposure string

const (
	// ExposurePath is the default: `https://<domain>/<name>`.
	ExposurePath Exposure = "path"
	// ExposureHost is `https://<app>.<domain>`, with its own listener and
	// certificate: an app whose UI writes absolute asset paths cannot live under
	// a prefix.
	ExposureHost Exposure = "host"
)

// Login is how a person gets into an app: through the box's one login, or with
// the app's own sign-in.
type Login string

const (
	// LoginPortal is the default: the app sits behind the box's one login, so
	// the edge asks for a session before it serves anything under it.
	LoginPortal Login = "portal"
	// LoginOwn is an app that signs its users in itself, on the name or path it is
	// served at: its host, or its whole path prefix, bypasses the login.
	LoginOwn Login = "own"
)

// Port is one node port an app declares.
type Port struct {
	// Block is the key under `apps.<app>` holding `port`, `service.type` and
	// `service.annotations`.
	Block string `yaml:"block"`
	// Row is the label `box configure` prints for the port it decides.
	Row string `yaml:"row"`
}

// App is one catalog entry.
type App struct {
	// Name is the app's key under `apps:` in values.yaml.
	Name string `yaml:"-"`
	// Description is one line, shown beside the app when init asks which apps
	// the box should have.
	Description string `yaml:"description"`
	// Group is the catalog group the app belongs to, named for the job rather
	// than the app family so a replacement lands in the group of what it
	// replaces. A grant's `allow` names apps and groups in one list.
	Group string `yaml:"group"`
	// Instances says the app takes more than one instance (the Arrs do); the
	// instances are the grant's.
	Instances bool `yaml:"instances"`
	// Default says init preselects the app.
	Default bool `yaml:"default"`
	// Exposure is how the chart serves it; empty means ExposurePath.
	Exposure Exposure `yaml:"exposure"`
	// Login is how a person gets in. Empty means LoginPortal.
	Login Login `yaml:"login"`
	// OIDC says the app signs in through the login's OIDC provider: the chart
	// gives it the issuer and a client secret, and the login registers a client
	// in this box's namespace.
	OIDC bool `yaml:"oidc"`
	// Calls lists the in-release apps this one connects to, and it is the only
	// such list: the chart derives the NetworkPolicy from it, so a missing entry
	// is a call the callee refuses. "sonarr"/"radarr" mean every instance.
	Calls []string `yaml:"calls"`
	// Requires is what has to run for this app to work: each entry is a set of
	// apps, at least one of which must be enabled. configure, apply and the chart
	// all refuse a selection that leaves one unmet, so the rule is this file's.
	Requires [][]string `yaml:"requires"`
	// ClientPaths are the request prefixes a phone or reader app reaches with
	// its own credential, under the app's own prefix: `/rest` for a Subsonic
	// client, `/opds` for an e-reader. The chart exempts exactly these from the
	// login and strips the login's forwarding headers on them, because such a
	// client can send neither a portal session nor a trustworthy `Remote-User`.
	ClientPaths []string `yaml:"clientPaths"`
	// PortalPaths are literal prefixes under a ClientPaths entry that stay behind
	// the box's login: the login asks for a session there and the route leaves its
	// forwarding headers intact. An app's auth routes belong here, so its own
	// sign-in is reached only through the portal.
	PortalPaths []string `yaml:"portalPaths"`
	// Snapshot lists the globs, relative to the app's config directory, whose
	// files an image upgrade can rewrite beyond going back: a migrated database
	// and its SQLite companions. box copies what they match before an update and
	// restores it if the update fails; an app without an entry has nothing to
	// restore.
	Snapshot []string `yaml:"snapshot"`
	// Ports are the node ports the app exposes, in the order they are decided.
	Ports []Port `yaml:"ports"`
	// Playback declares how box probes whether anyone is watching this app.
	Playback *Playback `yaml:"playback,omitempty"`
	// Questions are asked in this order, after the app is selected.
	Questions []Question `yaml:"questions"`
}

// Transient returns the app's transient questions, asked after apply's confirm.
func (a App) Transient() []Question {
	var out []Question
	for _, q := range a.Questions {
		if q.Transient() {
			out = append(out, q)
		}
	}
	return out
}

// Stored returns the app's questions whose answers go into the values file.
func (a App) Stored() []Question {
	var out []Question
	for _, q := range a.Questions {
		if !q.Transient() {
			out = append(out, q)
		}
	}
	return out
}

// Catalog is a chart's manifest, validated against that chart's own values.
type Catalog struct {
	apps   []App // manifest order
	byName map[string]int
	// groups is the manifest's `groups:` order, empty for a chart that lists none.
	groups []string
}

// Apps returns every entry in the order the manifest declares, which is the
// order box shows them in.
func (c *Catalog) Apps() []App {
	out := make([]App, len(c.apps))
	copy(out, c.apps)
	return out
}

// PickerApps returns every app in the order the app picker shows them: the
// catalog's groups in the order it lists them, and each group's apps in manifest
// order. A chart that lists no groups has them in the order their first app
// appears, so a picker never keeps a list of its own.
func (c *Catalog) PickerApps() []App {
	out := c.Apps()
	index := c.groupOrder()
	// A group the manifest does not name sorts last, so a chart missing the list
	// still reads in role order rather than putting one group first by accident.
	pos := func(group string) int {
		if i, ok := index[group]; ok {
			return i
		}
		return len(index)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return pos(out[i].Group) < pos(out[j].Group)
	})
	return out
}

// groupOrder is each group's place in the picker. A chart that names no order takes
// the groups in the order their first app appears.
func (c *Catalog) groupOrder() map[string]int {
	index := make(map[string]int, len(c.groups))
	for i, group := range c.groups {
		index[group] = i
	}
	if len(index) == 0 {
		for _, app := range c.apps {
			if _, ok := index[app.Group]; !ok {
				index[app.Group] = len(index)
			}
		}
	}
	return index
}

// OIDCApps is the enabled apps that sign in through the login, in manifest order:
// an app the catalog marks and this box did not install is not a client.
func (c *Catalog) OIDCApps(enabled []string) []string {
	on := make(map[string]bool, len(enabled))
	for _, name := range enabled {
		on[name] = true
	}
	var out []string
	for _, app := range c.apps {
		if app.OIDC && on[app.Name] {
			out = append(out, app.Name)
		}
	}
	return out
}

// Unmet returns one line per enabled app whose `requires` the enabled list does not
// satisfy, in manifest order: what the app needs and the two ways to settle it.
// configure and apply refuse with these before anything is written, and the chart
// refuses the same render, so no door keeps its own list.
func (c *Catalog) Unmet(enabled []string) []string {
	var out []string
	for _, need := range c.Needs(enabled) {
		out = append(out, unmetLine(need.App, need.OneOf))
	}
	return out
}

// Need is an enabled app and the apps it needs one of, none of them enabled (#546).
type Need struct {
	App   string
	OneOf []string
}

// Needs is Unmet's answer as data, in manifest order (#546).
func (c *Catalog) Needs(enabled []string) []Need {
	on := make(map[string]bool, len(enabled))
	for _, name := range enabled {
		on[name] = true
	}
	var out []Need
	for _, app := range c.apps {
		if !on[app.Name] {
			continue
		}
		for _, group := range app.Requires {
			if !slices.ContainsFunc(group, func(name string) bool { return on[name] }) {
				out = append(out, Need{App: app.Name, OneOf: group})
			}
		}
	}
	return out
}

// unmetLine is the sentence every door shows for one unmet requirement: the app, what
// it needs, and the two ways to settle it.
func unmetLine(app string, group []string) string {
	needs := strings.Join(group, " or ")
	if len(group) == 1 {
		return fmt.Sprintf("%s needs %s: switch %s on, or switch %s off", app, needs, needs, app)
	}
	return fmt.Sprintf("%s needs %s: switch one on, or switch %s off", app, needs, app)
}

// App returns one entry.
func (c *Catalog) App(name string) (App, bool) {
	i, ok := c.byName[name]
	if !ok {
		return App{}, false
	}
	return c.apps[i], true
}

// Names returns the app names in manifest order.
func (c *Catalog) Names() []string {
	out := make([]string, 0, len(c.apps))
	for _, a := range c.apps {
		out = append(out, a.Name)
	}
	return out
}

// Defaults returns the apps init preselects, in manifest order.
func (c *Catalog) Defaults() []string {
	var out []string
	for _, a := range c.apps {
		if a.Default {
			out = append(out, a.Name)
		}
	}
	return out
}

// manifest is the file's shape, decoded with KnownFields so a typo'd field is an
// error instead of a silently missing question.
type manifest struct {
	Apps map[string]manifestApp `yaml:"apps"`
	// Groups is the order the app picker shows the groups in, so the order a
	// person reads is the catalog's and not a list in box. A chart that names none
	// is read in the order each group's first app appears.
	Groups []string `yaml:"groups"`
}

type manifestApp struct {
	Description string     `yaml:"description"`
	Group       string     `yaml:"group"`
	Instances   bool       `yaml:"instances"`
	Default     bool       `yaml:"default"`
	Exposure    Exposure   `yaml:"exposure"`
	Login       Login      `yaml:"login"`
	OIDC        bool       `yaml:"oidc"`
	Calls       []string   `yaml:"calls"`
	Requires    [][]string `yaml:"requires"`
	ClientPaths []string   `yaml:"clientPaths"`
	PortalPaths []string   `yaml:"portalPaths"`
	Snapshot    []string   `yaml:"snapshot"`
	Ports       []Port     `yaml:"ports"`
	Playback    *Playback  `yaml:"playback"`
	Questions   []Question `yaml:"questions"`
}

// Error lists every problem with a manifest at once: a contributor who got the
// shape wrong wants the whole list, not one line per run.
type Error struct {
	Path     string
	Problems []string
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.Path)
	b.WriteString(":")
	for _, p := range e.Problems {
		b.WriteString("\n  ")
		b.WriteString(p)
	}
	return b.String()
}

// CheckRepositories refuses one blessed repository under two catalog apps: the
// admission policy narrows a grant by repository (docs/box.md), so a shared one
// could not say which app a namespace may run.
func (c *Catalog) CheckRepositories(variants []byte) error {
	images, err := admission.Images(variants)
	if err != nil {
		return err
	}
	owners := map[string][]string{}
	for _, app := range c.apps {
		for _, image := range images[app.Name] {
			repo := strings.TrimSpace(image.Repository)
			if repo == "" {
				continue
			}
			if n := len(owners[repo]); n == 0 || owners[repo][n-1] != app.Name {
				owners[repo] = append(owners[repo], app.Name)
			}
		}
	}
	var problems []string
	for repo, apps := range owners {
		if len(apps) < 2 {
			continue
		}
		problems = append(problems, fmt.Sprintf("variants.yaml: %s is the image of %s; one repository belongs to one app, because the admission policy narrows a grant by repository",
			repo, strings.Join(apps, " and ")))
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return errors.New(strings.Join(problems, "\n"))
}

// Load reads and validates the catalog manifest in a chart directory, with the
// values.yaml, values.schema.json and variants.yaml it shipped with. `box
// configure` reads a chart release instead and calls Parse with the first three.
func Load(dir string) (*Catalog, error) {
	raw, err := readCapped(filepath.Join(dir, FileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("chart %s: no %s; box configure builds its questions from it", dir, FileName)
		}
		return nil, fmt.Errorf("chart %s: %w", dir, err)
	}
	values, err := readCapped(filepath.Join(dir, "values.yaml"))
	if err != nil {
		return nil, fmt.Errorf("chart %s: values.yaml: %w", dir, err)
	}
	schema, err := readCapped(filepath.Join(dir, "values.schema.json"))
	if err != nil {
		return nil, fmt.Errorf("chart %s: values.schema.json: %w", dir, err)
	}
	variants, err := readCapped(filepath.Join(dir, variantsFile))
	if err != nil {
		return nil, fmt.Errorf("chart %s: %s: %w", dir, variantsFile, err)
	}
	cat, err := Parse(filepath.Join(dir, FileName), raw, values, schema)
	if err != nil {
		return nil, err
	}
	if err := cat.CheckRepositories(variants); err != nil {
		return nil, fmt.Errorf("chart %s: %w", dir, err)
	}
	return cat, nil
}

// Parse builds a catalog from the manifest bytes and the chart's values and
// schema; the split from Load is what lets the tests feed a hostile manifest.
func Parse(path string, raw, values, schema []byte) (*Catalog, error) {
	m, err := decodeManifest(path, raw)
	if err != nil {
		return nil, err
	}
	order, err := appOrder(raw)
	if err != nil {
		return nil, &Error{Path: path, Problems: []string{err.Error()}}
	}
	chartApps, err := valuesApps(values)
	if err != nil {
		return nil, fmt.Errorf("%s: values.yaml: %w", path, err)
	}
	sch, err := parseSchema(schema)
	if err != nil {
		return nil, fmt.Errorf("%s: values.schema.json: %w", path, err)
	}

	problems := appSetProblems(m, order, chartApps)
	cat, appProblems := buildApps(m, order, chartApps, sch)
	problems = append(problems, appProblems...)
	problems = append(problems, cat.setGroups(m.Groups)...)
	if len(problems) > 0 {
		return nil, &Error{Path: path, Problems: problems}
	}
	return cat, nil
}

// setGroups records the picker's group order and checks it against the apps: a
// group an app names and the list leaves out has no place in the order, and a
// listed group with no app is a hole in it.
func (c *Catalog) setGroups(groups []string) []string {
	at := make(map[string]int, len(groups))
	var problems []string
	for i, group := range groups {
		group = strings.TrimSpace(group)
		if group == "" {
			problems = append(problems, fmt.Sprintf("groups[%d]: is empty; name the catalog group it orders", i))
			continue
		}
		if j, dup := at[group]; dup {
			problems = append(problems, fmt.Sprintf("groups[%d]: %s is listed twice (also groups[%d])", i, group, j))
			continue
		}
		at[group] = i
		c.groups = append(c.groups, group)
	}
	if len(c.groups) == 0 {
		return problems
	}
	holds := make(map[string]bool, len(c.apps))
	for _, app := range c.apps {
		holds[app.Group] = true
		if _, ok := at[app.Group]; !ok {
			problems = append(problems, fmt.Sprintf("apps.%s.group: %s is not in the manifest's groups: list, so the picker has no place for it", app.Name, app.Group))
		}
	}
	for i, group := range c.groups {
		if !holds[group] {
			problems = append(problems, fmt.Sprintf("groups[%d]: %s is the group of no app; every listed group holds at least one", i, group))
		}
	}
	return problems
}

// decodeManifest decodes the manifest's first document. Unknown fields are a typo
// that would otherwise be a silently missing question, and a second document
// would be ignored rather than read.
func decodeManifest(path string, raw []byte) (*manifest, error) {
	var m manifest
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &Error{Path: path, Problems: []string{"is empty; a chart's catalog names its apps"}}
		}
		return nil, &Error{Path: path, Problems: []string{err.Error()}}
	}
	// A second document in the same file would be ignored by the decoder above,
	// so refuse it rather than silently reading only the first.
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, &Error{Path: path, Problems: []string{"has more than one YAML document"}}
	}
	return &m, nil
}

// appSetProblems checks the manifest's app set against the chart's: every entry
// names an app the chart has, and every chart app has an entry. A workload nobody
// can configure is as wrong as a question for an app that does not exist.
func appSetProblems(m *manifest, order []string, chartApps map[string]chartApp) []string {
	var problems []string
	if len(m.Apps) == 0 {
		problems = append(problems, "names no apps; a chart's catalog describes every app under `apps:` in values.yaml")
	}
	for _, name := range order {
		if _, ok := m.Apps[name]; !ok {
			// appOrder reads the same document, so this can only be a duplicate
			// `apps:` key, which yaml refuses first.
			problems = append(problems, fmt.Sprintf("apps.%s: declared twice", name))
		}
	}
	for _, name := range sortedKeys(m.Apps) {
		if _, ok := chartApps[name]; !ok {
			problems = append(problems, fmt.Sprintf("apps.%s: values.yaml has no such app; every entry here must name one", name))
		}
	}
	for _, name := range sortedKeys(chartApps) {
		if _, ok := m.Apps[name]; !ok {
			problems = append(problems, fmt.Sprintf("apps.%s: values.yaml has this app but the catalog does not; every app needs exactly one entry", name))
		}
	}
	return problems
}

// buildApps turns the manifest's entries into the catalog in manifest order,
// collecting every entry's problems. An entry with problems is still built: the
// problem list, not the build, refuses the manifest.
func buildApps(m *manifest, order []string, chartApps map[string]chartApp, sch *schema) (*Catalog, []string) {
	cat := &Catalog{byName: make(map[string]int, len(order))}
	var problems []string
	seen := map[string]bool{}
	ports := map[string]string{}
	for _, name := range order {
		entry, ok := m.Apps[name]
		if !ok || seen[name] {
			continue
		}
		seen[name] = true
		app := App{
			Name:        name,
			Description: strings.TrimSpace(entry.Description),
			Group:       strings.TrimSpace(entry.Group),
			Instances:   entry.Instances,
			Default:     entry.Default,
			Exposure:    entry.Exposure,
			Login:       entry.Login,
			OIDC:        entry.OIDC,
			Calls:       entry.Calls,
			Requires:    entry.Requires,
			ClientPaths: entry.ClientPaths,
			PortalPaths: entry.PortalPaths,
			Snapshot:    entry.Snapshot,
			Ports:       entry.Ports,
			Playback:    entry.Playback,
			Questions:   entry.Questions,
		}
		problems = append(problems, validateExposure(&app)...)
		problems = append(problems, validateLogin(&app)...)
		problems = append(problems, validateApp(&app, chartApps[name], chartApps, sch, ports)...)
		cat.byName[name] = len(cat.apps)
		cat.apps = append(cat.apps, app)
	}
	return cat, problems
}

// validateExposure checks how the chart serves the app. An unknown value would render the
// route under a path nobody meant. A host of its own is one name per instance
// (`s5n.appHost`): the first instance is named after the app, so an app with instances can
// be served at names of their own.
func validateExposure(app *App) []string {
	switch app.Exposure {
	case "", ExposurePath:
		app.Exposure = ExposurePath
		return nil
	case ExposureHost:
		return nil
	default:
		return []string{fmt.Sprintf("apps.%s.exposure: %q is not %s or %s", app.Name, app.Exposure, ExposurePath, ExposureHost)}
	}
}

// AppGroups maps every app to its catalog group: what a grant's `allow` list is
// expanded against, so a grant names groups and box knows which apps they hold.
func (c *Catalog) AppGroups() seedbox.AppGroups {
	out := make(seedbox.AppGroups, len(c.apps))
	for _, app := range c.apps {
		out[app.Name] = app.Group
	}
	return out
}

// NodePort is one node port the catalog declares: the app that exposes it, the
// values block beneath the app, the dotted path of the port itself and the row
// box prints for it.
type NodePort struct {
	App   string
	Block string
	Key   string
	Row   string
}

// NodePorts returns every declared node port in catalog order, which is the order
// `box configure` decides them in.
func (c *Catalog) NodePorts() []NodePort {
	var out []NodePort
	for _, a := range c.apps {
		for _, p := range a.Ports {
			out = append(out, NodePort{
				App:   a.Name,
				Block: p.Block,
				Key:   "apps." + a.Name + "." + p.Block + ".port",
				Row:   p.Row,
			})
		}
	}
	return out
}

// validateLogin checks how a person gets into the app, resolving an absent key so
// every caller has an answer.
func validateLogin(app *App) []string {
	switch app.Login {
	case "":
		app.Login = LoginPortal
		return nil
	case LoginPortal, LoginOwn:
		return nil
	default:
		return []string{fmt.Sprintf("apps.%s.login: %q is not %s or %s", app.Name, app.Login, LoginPortal, LoginOwn)}
	}
}

// SelfAuthenticating returns the apps that sign their users in themselves: the
// login gives each one a bypass, so a new app with its own sign-in is one manifest
// key and no box change.
func (c *Catalog) SelfAuthenticating() []string {
	var out []string
	for _, a := range c.apps {
		if a.Login == LoginOwn {
			out = append(out, a.Name)
		}
	}
	return out
}

// validateGroup checks an entry's catalog group: every app names one, it is never
// an app's own name (a grant names apps and groups in one list, so one word cannot
// mean both) and never `all`, which the grant reserves for every app.
func validateGroup(app *App, chartApps map[string]chartApp) []string {
	switch app.Group {
	case "":
		return []string{fmt.Sprintf("apps.%s.group: is missing; every app names one of the catalog's groups", app.Name)}
	case "all":
		return []string{fmt.Sprintf("apps.%s.group: \"all\" is the grant's word for every app; name the group %s belongs to", app.Name, app.Name)}
	}
	if _, ok := chartApps[app.Group]; ok {
		return []string{fmt.Sprintf("apps.%s.group: %q is an app's name; a grant names apps and groups in one list, so a group cannot be one", app.Name, app.Group)}
	}
	return nil
}

// validateApp checks one manifest entry: its description (init shows it), the
// instances flag against the shape values.yaml gives the app, the apps it says
// it dials, and every question. The messages name the entry, because that is
// what a contributor edits.
func validateApp(app *App, chart chartApp, chartApps map[string]chartApp, sch *schema, portRows map[string]string) []string {
	var problems []string
	problems = append(problems, validateGroup(app, chartApps)...)
	if app.Description == "" {
		problems = append(problems, fmt.Sprintf("apps.%s.description: is empty; configure shows it when it asks which apps the box has", app.Name))
	} else if strings.ContainsAny(app.Description, "\n\r") {
		problems = append(problems, fmt.Sprintf("apps.%s.description: must be one line", app.Name))
	}
	if app.Instances != chart.Instances {
		if app.Instances {
			problems = append(problems, fmt.Sprintf("apps.%s.instances: says the app takes instances, but values.yaml gives it no `instances` list", app.Name))
		} else {
			problems = append(problems, fmt.Sprintf("apps.%s.instances: values.yaml gives the app an `instances` list, so this must be true", app.Name))
		}
	}
	problems = append(problems, validateCalls(app, chartApps)...)
	problems = append(problems, validateRequires(app, chartApps)...)
	problems = append(problems, validateClientPaths(app)...)
	problems = append(problems, validatePortalPaths(app)...)
	problems = append(problems, validateSnapshot(app)...)
	problems = append(problems, validatePorts(app, sch, portRows)...)
	problems = append(problems, validatePlayback(app)...)
	return append(problems, validateQuestions(app, sch)...)
}

// validatePorts checks an entry's `ports` list against the chart's schema: each
// block must be one key under the app and hold the integer `port` the grant writes.
// Two entries sharing a block would decide one port twice, and two sharing a row
// would print two ports as one.
func validatePorts(app *App, sch *schema, portRows map[string]string) []string {
	var problems []string
	blocks := map[string]int{}
	for i := range app.Ports {
		p := &app.Ports[i]
		where := fmt.Sprintf("apps.%s.ports[%d]", app.Name, i)
		p.Block = strings.TrimSpace(p.Block)
		p.Row = strings.TrimSpace(p.Row)
		switch {
		case p.Block == "":
			problems = append(problems, fmt.Sprintf("%s.block: is empty; name the values block holding port, service.type and service.annotations", where))
		case strings.ContainsAny(p.Block, ".[]"):
			problems = append(problems, fmt.Sprintf("%s.block: %q is not one key under apps.%s", where, p.Block, app.Name))
		default:
			if j, dup := blocks[p.Block]; dup {
				problems = append(problems, fmt.Sprintf("%s.block: %s is declared twice (also ports[%d])", where, p.Block, j))
			} else {
				blocks[p.Block] = i
			}
			problems = append(problems, validateBlockKeys(app, p, sch, where)...)
		}
		switch {
		case p.Row == "":
			problems = append(problems, fmt.Sprintf("%s.row: is empty; it is the label box prints for this port", where))
		case strings.ContainsAny(p.Row, "\n\r"):
			problems = append(problems, fmt.Sprintf("%s.row: must be one line", where))
		default:
			if at, dup := portRows[p.Row]; dup {
				problems = append(problems, fmt.Sprintf("%s.row: %s is printed twice (also %s)", where, p.Row, at))
			} else {
				portRows[p.Row] = where
			}
		}
	}
	return problems
}

// validateBlockKeys checks the two keys one port block needs in the chart's schema:
// the integer `port` the grant writes, and the boolean `enabled` the user writes. The
// switch is never a grant key, or the user could not close a port root allowed.
func validateBlockKeys(app *App, p *Port, sch *schema, where string) []string {
	var problems []string
	portKey := "apps." + app.Name + "." + p.Block + ".port"
	node, err := sch.at(strings.Split(portKey, "."))
	switch {
	case err != nil:
		return append(problems, fmt.Sprintf("%s.block: %s: %v", where, portKey, err))
	case node == nil:
		return append(problems, fmt.Sprintf("%s.block: %s is not a key in values.schema.json", where, portKey))
	case nodeType(node) != "" && nodeType(node) != "integer":
		return append(problems, fmt.Sprintf("%s.block: %s is a %s in values.schema.json, so it holds no port", where, portKey, nodeType(node)))
	}
	switchKey := "apps." + app.Name + "." + p.Block + ".enabled"
	if rule, ok := seedbox.GrantRule(strings.Split(switchKey, ".")); ok {
		problems = append(problems, fmt.Sprintf("%s.block: %s is a grant key (%s); the grant owns the port and its Service, and the user opens or closes it",
			where, switchKey, rule.Path))
	}
	node, err = sch.at(strings.Split(switchKey, "."))
	switch {
	case err != nil:
		problems = append(problems, fmt.Sprintf("%s.block: %s: %v", where, switchKey, err))
	case node == nil:
		problems = append(problems, fmt.Sprintf("%s.block: %s is not a key in values.schema.json, so a helm install cannot close this port", where, switchKey))
	case nodeType(node) != "" && nodeType(node) != "boolean":
		problems = append(problems, fmt.Sprintf("%s.block: %s is a %s in values.schema.json, so it is no switch", where, switchKey, nodeType(node)))
	}
	return problems
}

// nodeType is a schema node's JSON type, "" when it names none.
func nodeType(node map[string]any) string {
	got, _ := node["type"].(string)
	return got
}

// validateCalls checks an entry's `calls` list, which the chart inverts for the
// NetworkPolicy: an unknown name renders a peer selector nothing matches, a
// self-reference an app admitting itself, and a repeat the same peer twice. Each
// is refused by name here.
func validateCalls(app *App, chartApps map[string]chartApp) []string {
	var problems []string
	seen := map[string]int{}
	for i, call := range app.Calls {
		where := fmt.Sprintf("apps.%s.calls[%d]", app.Name, i)
		name := strings.TrimSpace(call)
		if name == "" {
			problems = append(problems, fmt.Sprintf("%s: is empty; name the in-release app it dials, or drop the entry", where))
			continue
		}
		app.Calls[i] = name
		if name == app.Name {
			problems = append(problems, fmt.Sprintf("%s: %s cannot call itself; a release's peers are other apps", where, name))
			continue
		}
		if j, dup := seen[name]; dup {
			problems = append(problems, fmt.Sprintf("%s: %s is listed twice (also calls[%d])", where, name, j))
			continue
		}
		seen[name] = i
		if _, ok := chartApps[name]; !ok {
			problems = append(problems, fmt.Sprintf("%s: %q is not an app in this chart's catalog, so nothing would admit the call", where, name))
		}
	}
	return problems
}

// validateRequires checks an entry's `requires`: every name is an app this chart has, an
// app cannot require itself, a set names no app twice and is not empty. configure, apply
// and the chart read the rule from here, so a name nothing resolves is a requirement
// nothing can satisfy.
func validateRequires(app *App, chartApps map[string]chartApp) []string {
	var problems []string
	for i, group := range app.Requires {
		where := fmt.Sprintf("apps.%s.requires[%d]", app.Name, i)
		if len(group) == 0 {
			problems = append(problems, fmt.Sprintf("%s: is empty; name the apps one of which must be enabled, or drop the entry", where))
			continue
		}
		seen := map[string]int{}
		for j, name := range group {
			at := fmt.Sprintf("%s[%d]", where, j)
			name = strings.TrimSpace(name)
			group[j] = name
			if name == "" {
				problems = append(problems, fmt.Sprintf("%s: is empty; name an app of this chart", at))
				continue
			}
			if name == app.Name {
				problems = append(problems, fmt.Sprintf("%s: %s cannot require itself", at, name))
				continue
			}
			if k, dup := seen[name]; dup {
				problems = append(problems, fmt.Sprintf("%s: %s is listed twice (also requires[%d][%d])", at, name, i, k))
				continue
			}
			seen[name] = j
			if _, ok := chartApps[name]; !ok {
				problems = append(problems, fmt.Sprintf("%s: %q is not an app in this chart's catalog, so nothing could satisfy it", at, name))
			}
		}
	}
	return problems
}

// ClientPaths returns each app's client-API paths by app name, in manifest order:
// the login bypasses exactly these, and no other app path.
func (c *Catalog) ClientPaths() map[string][]string {
	out := make(map[string][]string, len(c.apps))
	for _, a := range c.apps {
		if len(a.ClientPaths) > 0 {
			out[a.Name] = append([]string(nil), a.ClientPaths...)
		}
	}
	return out
}

// PortalPaths returns each app's portal-only prefixes by app name, in manifest order:
// these stay behind the login even though a client path above them bypasses it.
func (c *Catalog) PortalPaths() map[string][]string {
	out := make(map[string][]string, len(c.apps))
	for _, a := range c.apps {
		if len(a.PortalPaths) > 0 {
			out[a.Name] = append([]string(nil), a.PortalPaths...)
		}
	}
	return out
}

// validatePortalPaths checks the prefixes that stay behind the login under a client
// path. They follow the client-path rules, and each must sit strictly under one of the
// app's client paths at a segment boundary, or it would either exempt nothing or
// claim the whole bypass.
func validatePortalPaths(app *App) []string {
	var problems []string
	seen := map[string]int{}
	for i, p := range app.PortalPaths {
		where := fmt.Sprintf("apps.%s.portalPaths[%d]", app.Name, i)
		p = strings.TrimSpace(p)
		app.PortalPaths[i] = p
		switch {
		case p == "":
			problems = append(problems, fmt.Sprintf("%s: is empty; name the path that stays behind the login, or drop the entry", where))
			continue
		case !strings.HasPrefix(p, "/"):
			problems = append(problems, fmt.Sprintf("%s: %q does not start with /", where, p))
			continue
		case p == "/":
			problems = append(problems, fmt.Sprintf("%s: / is the whole app; name the one path that stays behind the login", where))
			continue
		case strings.HasSuffix(p, "/"):
			problems = append(problems, fmt.Sprintf("%s: %q ends with /; the route and the login match the path and everything under it", where, p))
			continue
		case strings.Contains(p, "//"):
			problems = append(problems, fmt.Sprintf("%s: %q has an empty path segment", where, p))
			continue
		}
		if app.Exposure == ExposureHost {
			problems = append(problems, fmt.Sprintf("%s: apps.%s is served at a host of its own, where this prefix is the host's whole path; drop the entry", where, app.Name))
			continue
		}
		if !clientPath(p) {
			problems = append(problems, fmt.Sprintf("%s: %q holds a character a path has no business having (letters, digits, . _ ~ - and / only)", where, p))
			continue
		}
		if j, dup := seen[p]; dup {
			problems = append(problems, fmt.Sprintf("%s: %s is listed twice (also portalPaths[%d])", where, p, j))
			continue
		}
		seen[p] = i
		if app.Login == LoginOwn {
			problems = append(problems, fmt.Sprintf("%s: apps.%s signs its users in itself, so its whole path already bypasses the login; drop the entry", where, app.Name))
			continue
		}
		equal := false
		for _, cp := range app.ClientPaths {
			if p == cp {
				problems = append(problems, fmt.Sprintf("%s: %q is one of apps.%s's clientPaths, not under it; a portal path carves a prefix out of the bypass", where, p, app.Name))
				equal = true
				break
			}
		}
		if equal {
			continue
		}
		under := false
		for _, cp := range app.ClientPaths {
			if strings.HasPrefix(p, cp+"/") {
				under = true
				break
			}
		}
		if !under {
			problems = append(problems, fmt.Sprintf("%s: %q is not under any of apps.%s's clientPaths, so there is no bypass to carve it out of", where, p, app.Name))
		}
	}
	return problems
}

// validateClientPaths checks the prefixes a phone or reader app reaches directly.
// Each is one literal path under the app's prefix: the login's bypass is anchored
// to it and the route strips the login's headers on it, so a wildcard, a query or a
// trailing slash would exempt or strip something the contributor did not name. An
// app with its own sign-in already bypasses everything, so a path there would be a
// second, narrower statement of the same rule.
func validateClientPaths(app *App) []string {
	var problems []string
	seen := map[string]int{}
	for i, p := range app.ClientPaths {
		where := fmt.Sprintf("apps.%s.clientPaths[%d]", app.Name, i)
		p = strings.TrimSpace(p)
		app.ClientPaths[i] = p
		switch {
		case p == "":
			problems = append(problems, fmt.Sprintf("%s: is empty; name the path a client app reaches, or drop the entry", where))
			continue
		case !strings.HasPrefix(p, "/"):
			problems = append(problems, fmt.Sprintf("%s: %q does not start with /", where, p))
			continue
		case p == "/":
			problems = append(problems, fmt.Sprintf("%s: / is the whole app; name the one path its clients use", where))
			continue
		case strings.HasSuffix(p, "/"):
			problems = append(problems, fmt.Sprintf("%s: %q ends with /; the route and the login match the path and everything under it", where, p))
			continue
		case strings.Contains(p, "//"):
			problems = append(problems, fmt.Sprintf("%s: %q has an empty path segment", where, p))
			continue
		}
		if app.Exposure == ExposureHost {
			problems = append(problems, fmt.Sprintf("%s: apps.%s is served at a host of its own, where this prefix is the host's whole path; drop the entry", where, app.Name))
			continue
		}
		if !clientPath(p) {
			problems = append(problems, fmt.Sprintf("%s: %q holds a character a path has no business having (letters, digits, . _ ~ - and / only)", where, p))
			continue
		}
		if j, dup := seen[p]; dup {
			problems = append(problems, fmt.Sprintf("%s: %s is listed twice (also clientPaths[%d])", where, p, j))
			continue
		}
		seen[p] = i
		if app.Login == LoginOwn {
			problems = append(problems, fmt.Sprintf("%s: apps.%s signs its users in itself, so its whole path already bypasses the login; drop the entry", where, app.Name))
		}
	}
	return problems
}

// clientPath reports whether p is a literal URL path this manifest may exempt:
// segments of unreserved characters, with no dot segment to walk out of the app.
func clientPath(p string) bool {
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for _, r := range seg {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			case r == '.', r == '_', r == '~', r == '-':
			default:
				return false
			}
		}
	}
	return true
}

// validateSnapshot checks an entry's `snapshot` list: the globs that decide what
// box copies before an update and what a rollback deletes. One that is absolute or
// walks up is refused here, because the alternative is a copy that finds nothing
// or a restore that removes a file outside the app's config directory. The rule is
// internal/snapshot's; this adds the entry's location.
func validateSnapshot(app *App) []string {
	var problems []string
	seen := map[string]int{}
	for i, glob := range app.Snapshot {
		where := fmt.Sprintf("apps.%s.snapshot[%d]", app.Name, i)
		glob = strings.TrimSpace(glob)
		app.Snapshot[i] = glob
		if glob == "" {
			problems = append(problems, fmt.Sprintf("%s: is empty; name a file under the app's config directory, or drop the entry", where))
			continue
		}
		if j, dup := seen[glob]; dup {
			problems = append(problems, fmt.Sprintf("%s: %s is listed twice (also snapshot[%d])", where, glob, j))
			continue
		}
		seen[glob] = i
		if err := snapshot.CheckGlob(glob); err != nil {
			problems = append(problems, fmt.Sprintf("%s: %s: %v", where, glob, err))
		}
	}
	return problems
}

// validateQuestions checks one app's questions. Every message names the entry
// by its position in the file, which is what a contributor edits.
func validateQuestions(app *App, sch *schema) []string {
	var problems []string
	seen := map[string]int{}
	for i, q := range app.Questions {
		where := fmt.Sprintf("apps.%s.questions[%d]", app.Name, i)
		key := strings.TrimSpace(q.Key)
		if key == "" {
			problems = append(problems, fmt.Sprintf("%s.key: is empty; it is the values path the answer is written to", where))
			continue
		}
		if j, dup := seen[key]; dup {
			problems = append(problems, fmt.Sprintf("%s.key: %s is asked twice (also questions[%d])", where, key, j))
			continue
		}
		seen[key] = i
		problems = append(problems, validateQuestionText(q, where)...)
		kindProblems, known := validateQuestionKind(q, where)
		problems = append(problems, kindProblems...)
		if !known {
			continue
		}
		problems = append(problems, validateQuestionKey(key, where, q.Kind, sch)...)
	}
	return problems
}

// validateQuestionText checks the two lines init shows: the prompt it asks and
// the help under it. Both are one line, because init draws them in a fixed
// frame.
func validateQuestionText(q Question, where string) []string {
	var problems []string
	if strings.TrimSpace(q.Prompt) == "" {
		problems = append(problems, fmt.Sprintf("%s.prompt: is empty", where))
	} else if strings.ContainsAny(q.Prompt, "\n\r") {
		problems = append(problems, fmt.Sprintf("%s.prompt: must be one line", where))
	}
	if strings.ContainsAny(q.Help, "\n\r") {
		problems = append(problems, fmt.Sprintf("%s.help: must be one line", where))
	}
	return problems
}

// validateQuestionKind checks the kind and its default's type. known is false for a
// missing or unknown kind: every rule after it reads the kind.
func validateQuestionKind(q Question, where string) (problems []string, known bool) {
	switch q.Kind {
	case KindString, KindSecret, KindTransient:
		if q.Default != nil {
			if _, ok := q.Default.(string); !ok {
				problems = append(problems, fmt.Sprintf("%s.default: a %s question takes text, not %s", where, q.Kind, typeName(q.Default)))
			}
		}
	case KindBool:
		if q.Default != nil {
			if _, ok := q.Default.(bool); !ok {
				problems = append(problems, fmt.Sprintf("%s.default: a bool question takes true or false, not %s", where, typeName(q.Default)))
			}
		}
	case "":
		return []string{fmt.Sprintf("%s.kind: is missing; one of string, secret, bool, transient", where)}, false
	default:
		return []string{fmt.Sprintf("%s.kind: %q is not a kind box knows (string, secret, bool, transient)", where, q.Kind)}, false
	}
	return problems, true
}

// validateQuestionKey checks the key against the data contract: it must be a
// values path, not a list entry, not a grant key, described by the chart's own
// schema, and of the type the kind answers.
func validateQuestionKey(key, where string, kind Kind, sch *schema) []string {
	var problems []string
	path, err := seedbox.ParsePath(key)
	if err != nil {
		return []string{fmt.Sprintf("%s.key: %s: %v", where, key, err)}
	}
	for _, st := range path {
		if st.IsIndex {
			problems = append(problems, fmt.Sprintf("%s.key: %s names a list entry; a question answers one key", where, key))
			break
		}
	}
	// The grant is root's: a manifest must never be able to ask for the domain, a
	// host path, a uid, the namespace or the app list.
	if rule, ok := seedbox.GrantRule(path.Keys()); ok {
		return append(problems, fmt.Sprintf("%s.key: %s is set by %s (%s); the grant is box's question, never the catalog's",
			where, key, setBy(rule), rule.Why))
	}
	node, err := sch.at(path.Keys())
	if err != nil {
		return append(problems, fmt.Sprintf("%s.key: %s: %v", where, key, err))
	}
	if node == nil {
		return append(problems, fmt.Sprintf("%s.key: %s is not a key in values.schema.json", where, key))
	}
	if want := schemaType(kind); want != "" {
		if got, _ := node["type"].(string); got != "" && got != want {
			problems = append(problems, fmt.Sprintf("%s.key: %s is a %s in values.schema.json, so a %s question cannot answer it", where, key, got, kind))
		}
	}
	return problems
}

// setBy names who owns a grant key, so a rejected question says whose it is.
func setBy(rule seedbox.Rule) string {
	if rule.BoxSets {
		return "box"
	}
	return "the grant"
}

func schemaType(k Kind) string {
	switch k {
	case KindString, KindSecret, KindTransient:
		return "string"
	case KindBool:
		return "boolean"
	}
	return ""
}

func typeName(v any) string {
	switch v.(type) {
	case string:
		return "text"
	case bool:
		return "true/false"
	case int, int64, uint64, float64:
		return "a number"
	case []any:
		return "a list"
	case map[string]any:
		return "a mapping"
	}
	return fmt.Sprintf("%T", v)
}

// chartApp is what values.yaml says about one app.
type chartApp struct {
	Instances bool
}

// valuesApps reads the app keys and whether each declares an instances list.
func valuesApps(src []byte) (map[string]chartApp, error) {
	var doc struct {
		Apps map[string]map[string]any `yaml:"apps"`
	}
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, err
	}
	out := make(map[string]chartApp, len(doc.Apps))
	for name, entry := range doc.Apps {
		_, instances := entry["instances"]
		out[name] = chartApp{Instances: instances}
	}
	return out, nil
}

// appOrder is the manifest's `apps:` key order, which init shows: a Go map loses
// it, so it is read once from the node tree.
func appOrder(raw []byte) ([]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "apps" {
			continue
		}
		apps := root.Content[i+1]
		if apps.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("apps: must be a mapping of app names")
		}
		out := make([]string, 0, len(apps.Content)/2)
		seen := map[string]bool{}
		for j := 0; j+1 < len(apps.Content); j += 2 {
			name := apps.Content[j].Value
			if seen[name] {
				return nil, fmt.Errorf("apps.%s: is declared twice", name)
			}
			seen[name] = true
			out = append(out, name)
		}
		return out, nil
	}
	return nil, nil
}

// readCapped reads a chart file, refusing one over the cap: half a manifest is
// worse than none.
func readCapped(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxManifest+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxManifest {
		return nil, fmt.Errorf("%s is larger than %d bytes; a catalog manifest is a few KB", path, MaxManifest)
	}
	return data, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
