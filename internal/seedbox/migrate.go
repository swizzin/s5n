package seedbox

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// GrantUser is the account a grant belongs to: the grant file is named for it.
// `root` is the host owner's own box, the one `box configure` writes.
func GrantUser(grantPath string) string {
	return strings.TrimSuffix(filepath.Base(grantPath), ".yaml")
}

// MigrateGrant moves a grant written before the allowlist to the two files this
// box reads now: each `apps.<app>.enabled` and each instance's `enabled` becomes
// the user's, and the grant gets `allow:` naming exactly the apps that were on, by
// name (root's own grant gets `all`).
//
// It is idempotent: a grant with no old `enabled` key is left untouched. A grant
// holding both shapes is refused with one plain line, because box cannot tell
// which one root meant. It writes the values first and the grant second, so a
// failure between them leaves the old grant to be migrated again.
func (s *Seedbox) MigrateGrant() (bool, error) {
	g := s.Grant
	if !g.Exists {
		return false, nil
	}
	_, hasAllow := g.data["allow"]
	old, err := grantEnabled(g.data)
	if err != nil {
		return false, err
	}
	if !old.present {
		return false, nil
	}
	if hasAllow {
		return false, fmt.Errorf("%s has both allow: and %s; move the enabled keys to %s by hand, or delete allow: and run this again",
			g.Path, old.firstKey(), s.Values.Path)
	}

	var edits []Edit
	for _, app := range sortedBoolKeys(old.apps) {
		edits = append(edits, Edit{Path: "apps." + app + ".enabled", Value: old.apps[app]})
		if run, ok := old.run[app]; ok {
			edits = append(edits, Edit{Path: "apps." + app + "." + ValuesRunKey, Value: run})
		}
	}
	if err := s.EditValues(edits, nil); err != nil {
		return false, err
	}

	if old.allApps {
		if err := s.DeleteGrant("apps"); err != nil {
			return false, err
		}
	} else {
		for _, app := range old.deleteApps {
			if err := s.DeleteGrant("apps." + app); err != nil {
				return false, err
			}
		}
	}
	for _, app := range old.deleteEnabled {
		if err := s.DeleteGrant("apps." + app + ".enabled"); err != nil {
			return false, err
		}
	}
	for _, path := range old.deleteInstanceEnabled {
		if err := s.DeleteGrant(path); err != nil {
			return false, err
		}
	}

	allow := []string{All}
	if GrantUser(g.Path) != "root" {
		allow = []string{}
		for _, app := range sortedBoolKeys(old.apps) {
			if old.apps[app] {
				allow = append(allow, app)
			}
		}
		sort.Strings(allow)
	}
	if err := s.SetGrant("allow", allow); err != nil {
		return false, err
	}
	return true, nil
}

// oldGrant is what a pre-allowlist grant still says: which apps and instances it
// switched on, and which keys the migration removes.
type oldGrant struct {
	present bool
	apps    map[string]bool
	// run is the instance names each app runs, for an app whose list carries
	// enabled; an app with no list key has no run entry.
	run map[string][]string
	// deleteApps are app entries whose only key was enabled, so the entry goes.
	deleteApps []string
	// deleteEnabled are the `enabled` keys inside entries that hold more.
	deleteEnabled []string
	// deleteInstanceEnabled are list entries' `enabled` keys.
	deleteInstanceEnabled []string
	// allApps says every app entry is removed, so the mapping goes with them.
	allApps bool
	first   string
}

// sortedBoolKeys is sortedKeys for the yes-or-no map oldGrant keeps.
func sortedBoolKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (o oldGrant) firstKey() string {
	if o.first == "" {
		return "apps.<app>.enabled"
	}
	return o.first
}

// grantEnabled reads the old shape out of a grant's data, refusing a value that is
// not a yes or no.
//
//nolint:gocognit // the old shape is three nested readings: app flag, its entry, its instances
func grantEnabled(grant map[string]any) (oldGrant, error) {
	out := oldGrant{apps: map[string]bool{}, run: map[string][]string{}}
	apps, _ := grant["apps"].(map[string]any)
	for _, app := range sortedKeys(apps) {
		entry, ok := apps[app].(map[string]any)
		if !ok {
			continue
		}
		if raw, has := entry["enabled"]; has {
			on, ok := raw.(bool)
			if !ok {
				return out, fmt.Errorf("apps.%s.enabled is %v, not a yes or no: fix the grant by hand", app, raw)
			}
			out.present = true
			out.apps[app] = on
			if out.first == "" {
				out.first = "apps." + app + ".enabled"
			}
			if len(entry) == 1 {
				out.deleteApps = append(out.deleteApps, app)
			} else {
				out.deleteEnabled = append(out.deleteEnabled, app)
			}
		}
		instances, _ := entry["instances"].([]any)
		hasInstanceEnabled := false
		var names []string
		for i, raw := range instances {
			inst, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			flag, has := inst["enabled"]
			if !has {
				continue
			}
			on, ok := flag.(bool)
			if !ok {
				return out, fmt.Errorf("apps.%s.instances[%d].enabled is %v, not a yes or no: fix the grant by hand", app, i, flag)
			}
			out.present = true
			hasInstanceEnabled = true
			out.deleteInstanceEnabled = append(out.deleteInstanceEnabled, fmt.Sprintf("apps.%s.instances[%d].enabled", app, i))
			if on {
				suffix, _ := inst["suffix"].(string)
				names = append(names, instanceName(app, suffix))
			}
		}
		if !hasInstanceEnabled {
			continue
		}
		on := out.apps[app]
		if _, ok := out.apps[app]; !ok {
			on = true // a list that says enabled, whose app key was already gone
		}
		if on {
			if names == nil {
				names = []string{}
			}
			out.run[app] = names
		}
	}
	if len(apps) > 0 && len(out.deleteApps) == len(apps) {
		out.allApps = true
	}
	return out, nil
}
