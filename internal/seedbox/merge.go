package seedbox

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/say"
)

// AppGroups maps every app a chart's catalog names to its group: what a grant's
// `allow` list is expanded against.
type AppGroups map[string]string

// All is the grant's word for every app the catalog names.
const All = "all"

// ValuesRunKey is the box-only values key under one app entry holding the instance
// names the user runs, `apps.sonarr.run: [sonarr, sonarr-4k]`. It never reaches the
// chart: Merge folds it into the grant's instance list as each entry's `enabled`.
const ValuesRunKey = "run"

// Merge returns the values document box hands Helm: the user's values with the
// grant overlaid.
//
// Grant wins, and a list is replaced whole: `helm -f` replaces a list, and the
// grant's app lists are owned as a unit. A grant key in values is an error, not a
// value to override, because a user who sets gateway.host and sees no change will
// assume it worked; the error names the key and line in both directions.
//
// The grant allows apps and the values turn them on. An app the values enable that
// the grant does not allow is refused, naming both files' lines; the values'
// `run` key is folded into the grant's instance list and removed, because the
// chart has no such key.
//
// Merge reads the two files and the catalog's groups and nothing else. The keys box
// writes from its own decision belong to Effective, which knows the release being
// installed.
func (s *Seedbox) Merge() (map[string]any, error) {
	if err := s.validateGrant(); err != nil {
		return nil, err
	}
	allowed, err := s.Allowed()
	if err != nil {
		return nil, err
	}
	if err := s.checkValues(allowed); err != nil {
		return nil, err
	}
	out := cloneMap(s.Values.data)
	grant := s.foldedGrant()
	// `run` is box's, not the chart's: the fold above used it and the release must
	// never see it.
	if apps, ok := out["apps"].(map[string]any); ok {
		for _, entry := range apps {
			if cfg, ok := entry.(map[string]any); ok {
				delete(cfg, ValuesRunKey)
			}
		}
	}
	overlay(out, grant, nil)
	if _, ok := out["apps"]; !ok {
		out["apps"] = map[string]any{}
	}
	return out, nil
}

// AllowSet is the apps a grant's `allow` list names, expanded against the catalog:
// a set of app names, or every app when the list says `all`.
type AllowSet struct {
	apps map[string]bool
	all  bool
}

// Has reports whether the set allows an app.
func (a AllowSet) Has(name string) bool { return a.all || a.apps[name] }

// All reports whether the set is the grant's `all`.
func (a AllowSet) All() bool { return a.all }

// Apps returns the app names the set holds, sorted; a set of every app holds only
// the names it was given, because only the catalog knows the rest.
func (a AllowSet) Apps() []string {
	out := make([]string, 0, len(a.apps))
	for name := range a.apps {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Allowed expands the grant's `allow` list, the whole refused key, into the set of
// apps this box may run: app names, catalog groups and `all`. A grant without
// `allow` is an error naming the key, because a missing key never means every app.
func (s *Seedbox) Allowed() (AllowSet, error) {
	g := s.Grant
	node, ok, err := g.lookup("allow")
	if err != nil {
		return AllowSet{}, err
	}
	if !ok {
		return AllowSet{}, fmt.Errorf("%s: allow is missing; it names the apps and catalog groups this box may run", g.Path)
	}
	if node.Kind != yaml.SequenceNode {
		return AllowSet{}, fmt.Errorf("%s:%d: allow must be a list of app names, catalog groups and all, not a %s", g.Path, node.Line, kindName(node))
	}
	groups := map[string]bool{}
	for _, group := range s.Groups {
		groups[group] = true
	}
	set := AllowSet{apps: make(map[string]bool, len(s.Groups))}
	for _, item := range node.Content {
		word := strings.TrimSpace(item.Value)
		switch {
		case item.Kind != yaml.ScalarNode || item.Tag != "!!str" || word == "":
			return AllowSet{}, fmt.Errorf("%s:%d: allow holds a list of app names, catalog groups and all", g.Path, item.Line)
		case word == All:
			set.all = true
			for name := range s.Groups {
				set.apps[name] = true
			}
		case groups[word]:
			for name, group := range s.Groups {
				if group == word {
					set.apps[name] = true
				}
			}
		case s.Groups != nil:
			if _, ok := s.Groups[word]; !ok {
				return AllowSet{}, fmt.Errorf("%s:%d: allow: %q is neither an app nor a catalog group this release names", g.Path, item.Line, word)
			}
			set.apps[word] = true
		case s.Groups == nil:
			// No catalog was read: an app name is still one word the set can hold,
			// but a group cannot be expanded without the chart's manifest.
			set.apps[word] = true
		}
	}
	return set, nil
}

// overlay applies src on top of dst: scalars and lists are replaced, mappings are
// merged key by key so a grant's global.puid does not discard the user's
// global.tz. A BoxOnly key is skipped at any depth: it is box's own record and
// never a chart value.
//
// A branch absent from dst is built as a mapping rather than copied whole, or a
// BoxOnly leaf under a key the chart does not default (a grant's storage.mounts.<name>)
// would ride into the values.
func overlay(dst, src map[string]any, path []string) {
	for k, v := range src {
		keys := make([]string, len(path)+1)
		copy(keys, path)
		keys[len(path)] = k
		if rule, ok := GrantRule(keys); ok && rule.BoxOnly {
			continue
		}
		if sm, ok := v.(map[string]any); ok {
			dm, ok := dst[k].(map[string]any)
			if !ok {
				dm = map[string]any{}
			}
			overlay(dm, sm, keys)
			if len(dm) > 0 || len(sm) == 0 {
				dst[k] = dm
			}
			continue
		}
		dst[k] = cloneValue(v)
	}
}

// validateGrant checks the current grant shape: no user-owned app switches, the
// required keys present, and allow present as a list. Catalog-dependent word checks
// stay in Merge, where the release's groups are known.
func (s *Seedbox) validateGrant() error {
	if err := s.checkGrant(); err != nil {
		return err
	}
	_, err := s.Allowed()
	return err
}

// checkGrant refuses a grant that says something the grant cannot say: a typo'd
// key (otherwise tuned in two places), a missing domain, or an app entry that does
// not say whether the app exists.
func (s *Seedbox) checkGrant() error {
	g := s.Grant
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if _, ok := g.data["namespace"]; !ok {
		add("%s: namespace is missing; it names the release namespace", g.Path)
	}
	if _, ok, _ := g.lookup("gateway.host"); !ok {
		add("%s: gateway.host is missing; a seedbox needs a domain", g.Path)
	}

	walkKeys(g.root, nil, func(keys []string, key, val *yaml.Node) bool {
		if app, block, on := appSwitch(keys); on {
			if block == "" {
				add("%s:%d: apps.%s.enabled is the user's now; the grant allows apps with allow:, and the values file turns them on",
					g.Path, key.Line, app)
			} else {
				add("%s:%d: apps.%s.%s.enabled is the user's; allowing the app reserves the port and the values file opens or closes it",
					g.Path, key.Line, app, block)
			}
			return false
		}
		if val.Kind == yaml.MappingNode {
			return true // a branch is not a decision; its leaves are
		}
		rule, ok := GrantRule(keys)
		switch {
		case ok && rule.BoxOnly:
		case ok && rule.BoxSets:
			how := "box derives it from what the grant already says"
			if rule.Fixed {
				how = "box sets it itself"
			}
			add("%s:%d: %s is box's; %s, so it does not belong in either file",
				g.Path, key.Line, strings.Join(keys, "."), how)
		case !ok:
			add("%s:%d: %s is not a grant key; a grant holds only what decides isolation and which apps exist, so this belongs in the user's values file",
				g.Path, key.Line, strings.Join(keys, "."))
		}
		return true
	})

	if apps, ok := g.data["apps"].(map[string]any); ok {
		for _, name := range sortedKeys(apps) {
			entry, ok := apps[name].(map[string]any)
			if !ok {
				add("%s: apps.%s must be a mapping", g.Path, name)
				continue
			}
			// The instance list stays whole, and says which instances exist; the
			// user's values say which of them run. walkKeys never descends a list,
			// so the entry's own keys are checked here.
			instances, _ := entry["instances"].([]any)
			for i, raw := range instances {
				inst, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				if _, has := inst["enabled"]; has {
					add("%s: apps.%s.instances[%d].enabled is not the grant's; a granted instance runs when the user names it in the values file's apps.%s.%s", g.Path, name, i, name, ValuesRunKey)
				}
			}
		}
	}

	if len(problems) > 0 {
		return errors.New(say.PrintableLines(strings.Join(problems, "\n")))
	}
	return nil
}

// appSwitch reports whether a grant's key path says something runs, which is the user's:
// `apps.<app>.enabled`, or a granted port's `apps.<app>.<block>.enabled`. The block is ""
// for the app itself.
func appSwitch(keys []string) (app, block string, ok bool) {
	if len(keys) < 3 || len(keys) > 4 || keys[0] != "apps" || keys[len(keys)-1] != "enabled" {
		return "", "", false
	}
	if len(keys) == 3 {
		return keys[1], "", true
	}
	return keys[1], keys[2], true
}

// checkValues refuses every grant key a user's file sets, all at once. A branch is
// not a decision, so a rule on a branch reports the leaves beneath it.
//
//nolint:gocognit // every refusal names a key and its line: one pass reads better than five
func (s *Seedbox) checkValues(allowed AllowSet) error {
	v := s.Values
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	walkKeys(v.root, nil, func(keys []string, key, val *yaml.Node) bool {
		if val.Kind == yaml.MappingNode {
			return true
		}
		rule, ok := GrantRule(keys)
		if !ok {
			return true
		}
		by := "the grant"
		if rule.BoxSets {
			by = "box"
		}
		problems = append(problems, fmt.Sprintf("%s:%d: %s is set by %s (%s); remove it from this file",
			v.Path, key.Line, strings.Join(keys, "."), by, rule.Why))
		return true
	})
	// An app is on only if the grant allows it: the allowlist is root's, and a
	// values file that names an app nobody allowed is turned away by name, with
	// both files' lines so the person can see which one to change.
	allowLine := 0
	if node, ok, _ := s.Grant.lookup("allow"); ok {
		allowLine = node.Line
	}
	apps, _ := v.data["apps"].(map[string]any)
	for _, name := range sortedKeys(apps) {
		entry, ok := apps[name].(map[string]any)
		if !ok {
			continue
		}
		if on, _ := entry["enabled"].(bool); on && !allowed.Has(name) {
			line := 0
			if n, ok, _ := v.lookup("apps." + name + ".enabled"); ok {
				line = n.Line
			}
			add("%s:%d: apps.%s.enabled turns on an app the grant does not allow (%s:%d: allow:); ask root to allow it, or turn it off",
				v.Path, line, name, s.Grant.Path, allowLine)
		}
		run, ok := entry[ValuesRunKey]
		if !ok {
			continue
		}
		list, ok := run.([]any)
		if !ok {
			add("%s: apps.%s.%s must be a list of instance names", v.Path, name, ValuesRunKey)
			continue
		}
		for _, item := range list {
			instance, ok := item.(string)
			if !ok || strings.TrimSpace(instance) == "" {
				add("%s: apps.%s.%s holds an instance name as text", v.Path, name, ValuesRunKey)
				continue
			}
			instance = strings.TrimSpace(instance)
			app, suffix, known := splitInstance(instance, s.Groups)
			if !known || app != name {
				add("%s: apps.%s.%s: %q is not an instance of %s", v.Path, name, ValuesRunKey, instance, name)
				continue
			}
			if !allowed.Has(app) {
				add("%s:%d: apps.%s.%s: %q is an app the grant does not allow (%s:%d: allow:)",
					v.Path, nodeLine(v, "apps."+name+"."+ValuesRunKey), name, ValuesRunKey, instance, s.Grant.Path, allowLine)
				continue
			}
			if !grantHoldsInstance(s.Grant.data, app, suffix) {
				add("%s:%d: apps.%s.%s: %q is not an instance the grant holds; root adds one with box allow %s --instance %s",
					v.Path, nodeLine(v, "apps."+name+"."+ValuesRunKey), name, ValuesRunKey, instance, app, suffix)
			}
		}
	}
	if len(problems) > 0 {
		return errors.New(say.PrintableLines(strings.Join(problems, "\n")))
	}
	return nil
}

// foldedGrant is the grant with each instance's `enabled` written from the values'
// `run` list, because the chart reads one list and the user decides it by name.
func (s *Seedbox) foldedGrant() map[string]any {
	grant := cloneMap(s.Grant.data)
	apps, _ := grant["apps"].(map[string]any)
	values, _ := s.Values.data["apps"].(map[string]any)
	for name, raw := range values {
		entry, _ := raw.(map[string]any)
		raw, named := entry[ValuesRunKey]
		run, _ := raw.([]any)
		on := make(map[string]bool, len(run))
		for _, item := range run {
			if text, ok := item.(string); ok {
				on[strings.TrimSpace(text)] = true
			}
		}
		// No `run` at all is the default instance, so `enabled: true` written by
		// hand starts the app rather than none of its workloads.
		if !named {
			on[name] = true
		}
		cfg, _ := apps[name].(map[string]any)
		instances, _ := cfg["instances"].([]any)
		for _, raw := range instances {
			inst, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			suffix, _ := inst["suffix"].(string)
			inst["enabled"] = on[instanceName(name, suffix)]
		}
	}
	// A grant's instance list replaced the chart's defaults, so an entry the
	// values do not name is off: root allows an instance, the user runs it.
	for name, raw := range apps {
		cfg, _ := raw.(map[string]any)
		instances, _ := cfg["instances"].([]any)
		if len(instances) == 0 {
			continue
		}
		if _, ok := values[name]; ok {
			continue
		}
		for _, raw := range instances {
			if inst, ok := raw.(map[string]any); ok {
				inst["enabled"] = false
			}
		}
	}
	return grant
}

// nodeLine is one key's line in a document, 0 when it is not there.
func nodeLine(d *Doc, path string) int {
	if n, ok, _ := d.lookup(path); ok {
		return n.Line
	}
	return 0
}

// splitInstance names the app a values run entry belongs to, and the suffix inside
// it: `sonarr` is the default instance and `sonarr-4k` the 4k one.
func splitInstance(name string, groups AppGroups) (app, suffix string, ok bool) {
	if _, ok := groups[name]; ok {
		return name, "", true
	}
	best := ""
	for candidate := range groups {
		if strings.HasPrefix(name, candidate+"-") && len(candidate) > len(best) {
			best = candidate
		}
	}
	if best == "" {
		return "", "", false
	}
	return best, strings.TrimPrefix(name, best+"-"), true
}

// grantHoldsInstance reports whether the grant's instance list for an app names the
// suffix. An app the grant gives no list holds only its default instance.
func grantHoldsInstance(grant map[string]any, app, suffix string) bool {
	if suffix == "" {
		return true
	}
	apps, _ := grant["apps"].(map[string]any)
	entry, _ := apps[app].(map[string]any)
	list, _ := entry["instances"].([]any)
	for _, raw := range list {
		inst, _ := raw.(map[string]any)
		if got, _ := inst["suffix"].(string); got == suffix {
			return true
		}
	}
	return false
}

// instanceName is the workload name the chart derives from an app and a suffix.
func instanceName(app, suffix string) string {
	if suffix == "" {
		return app
	}
	return app + "-" + suffix
}

// walkKeys visits every mapping key in the document, outermost first. A list is
// not descended: lists are values, replaced whole. The callback answers whether
// to descend into a mapping value.
func walkKeys(n *yaml.Node, keys []string, fn func(keys []string, key, val *yaml.Node) bool) {
	if n == nil || n.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		child := make([]string, len(keys)+1)
		copy(child, keys)
		child[len(keys)] = k.Value
		if fn(child, k, v) && v.Kind == yaml.MappingNode {
			walkKeys(v, child, fn)
		}
	}
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
