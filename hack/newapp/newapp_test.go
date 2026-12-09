package newapp

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/catalog"
)

// root is the repository, from hack/newapp.
const root = "../.."

// digest is the one shape a released image's digest has: the listing and the archive
// both name the manifest list by it, so a variant without one is an image nothing pinned.
var digest = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

// load is the chart's catalog, validated: every test starts from the app set box reads.
func load(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.Load(filepath.Join(root, "charts/s5n"))
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	return cat
}

// readYAML decodes one file into a general mapping.
func readYAML[T any](t *testing.T, path string) T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out T
	if err := yaml.Unmarshal(raw, &out); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return out
}

// TestEveryCatalogAppHasABlessedVariant: the image an app runs comes only from
// variants.yaml, so an app with no entry there renders no pod at all, and one of its
// variants without a repository, tag or digest is an image the chart never fixed.
func TestEveryCatalogAppHasABlessedVariant(t *testing.T) {
	cat := load(t)
	variants := readYAML[map[string]map[string]struct {
		Repository string `yaml:"repository"`
		Tag        string `yaml:"tag"`
		Digest     string `yaml:"digest"`
	}](t, "charts/s5n/variants.yaml")
	values := readYAML[struct {
		Apps map[string]struct {
			Image struct {
				Variant string `yaml:"variant"`
			} `yaml:"image"`
		} `yaml:"apps"`
	}](t, "charts/s5n/values.yaml")

	for _, app := range cat.Apps() {
		blocks, ok := variants[app.Name]
		if !ok || len(blocks) == 0 {
			t.Errorf("catalog app %q has no entry in charts/s5n/variants.yaml", app.Name)
			continue
		}
		for name, v := range blocks {
			where := "charts/s5n/variants.yaml: " + app.Name + "." + name
			if v.Repository == "" {
				t.Errorf("%s has no repository", where)
			}
			switch v.Tag {
			case "":
				t.Errorf("%s has no tag", where)
			case "latest", "rolling":
				t.Errorf("%s is tagged %q: a blessed variant is a fixed build", where, v.Tag)
			}
			if !digest.MatchString(v.Digest) {
				t.Errorf("%s has no sha256 digest (got %q)", where, v.Digest)
			}
		}
		chosen := values.Apps[app.Name].Image.Variant
		if chosen == "" {
			t.Errorf("apps.%s.image.variant: charts/s5n/values.yaml names no variant", app.Name)
			continue
		}
		if _, ok := blocks[chosen]; !ok {
			t.Errorf("apps.%s.image.variant: %q is not a blessed variant in charts/s5n/variants.yaml", app.Name, chosen)
		}
	}
}

// TestEveryCatalogAppHasASchemaEntry: values.yaml's app and the schema's definition are
// one entry, and helm refuses a key its app's schema does not hold. The entry must still
// be an object with the three keys every app's values carry.
func TestEveryCatalogAppHasASchemaEntry(t *testing.T) {
	cat := load(t)
	schema := readYAML[map[string]any](t, "charts/s5n/values.schema.json")
	apps := at(schema, "properties", "apps", "properties")
	if apps == nil {
		t.Fatal("charts/s5n/values.schema.json has no properties.apps.properties")
	}
	for _, app := range cat.Apps() {
		node := at(apps, app.Name)
		if node == nil {
			t.Errorf("catalog app %q has no entry under properties.apps.properties in charts/s5n/values.schema.json", app.Name)
			continue
		}
		entry := resolve(t, schema, node)
		for _, key := range []string{"enabled", "image", "port"} {
			if at(entry, "properties", key) == nil {
				t.Errorf("properties.apps.properties.%s: no %q in its schema", app.Name, key)
			}
		}
	}
}

// TestEveryCatalogAppIsInItsGroupsBoxDocRow: docs/box.md's group table is what a person
// reads to decide a grant's `allow:`, so an app missing from its group's row is an app
// nobody knows is in it.
func TestEveryCatalogAppIsInItsGroupsBoxDocRow(t *testing.T) {
	cat := load(t)
	raw, err := os.ReadFile(filepath.Join(root, "docs/box.md"))
	if err != nil {
		t.Fatalf("read docs/box.md: %v", err)
	}
	rows := groupRows(string(raw))
	for _, app := range cat.Apps() {
		apps, ok := rows[app.Group]
		if !ok {
			t.Errorf("docs/box.md has no row for the catalog group %q (app %q)", app.Group, app.Name)
			continue
		}
		if !apps[app.Name] {
			t.Errorf("docs/box.md's %q row does not name %q", app.Group, app.Name)
		}
	}
}

// groupRows is the group table's rows: each group's name and the apps its cell lists.
// A parenthetical after an app (nzbhydra2's) is not part of the name.
func groupRows(doc string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, line := range strings.Split(doc, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 4 {
			continue
		}
		group := strings.Trim(strings.TrimSpace(cells[1]), "`")
		if group == "" || strings.Contains(group, " ") {
			continue
		}
		apps := map[string]bool{}
		for _, item := range strings.Split(cells[2], ",") {
			if name, _, _ := strings.Cut(strings.TrimSpace(item), " "); name != "" {
				apps[name] = true
			}
		}
		out[group] = apps
	}
	return out
}

// TestEveryCatalogAppIsOnInTheAllAppsRender: charts/s5n/ci/all-apps-values.yaml is the one
// render that carries every pod, every NetworkPolicy edge and every blessed variant at
// once, and hack/validate-chart.sh renders it against three Kubernetes versions. An app
// left off is a chart nothing validated, and a variants entry nothing resolved.
func TestEveryCatalogAppIsOnInTheAllAppsRender(t *testing.T) {
	cat := load(t)
	values := readYAML[map[string]any](t, "charts/s5n/values.yaml")
	all := readYAML[map[string]any](t, "charts/s5n/ci/all-apps-values.yaml")
	base := at(values, "apps")
	over := at(all, "apps")
	for _, app := range cat.Apps() {
		cfg := map[string]any{}
		if m, ok := at(base, app.Name).(map[string]any); ok {
			for k, v := range m {
				cfg[k] = v
			}
		}
		if m, ok := at(over, app.Name).(map[string]any); ok {
			for k, v := range m {
				cfg[k] = v
			}
		}
		if !enabled(cfg) {
			t.Errorf("charts/s5n/ci/all-apps-values.yaml leaves catalog app %q off: turn it on there", app.Name)
		}
	}
}

// enabled is whether one app's merged values run a pod: its `enabled` switch, and for an
// app with instances, one instance too.
func enabled(cfg map[string]any) bool {
	on, _ := cfg["enabled"].(bool)
	if !on {
		return false
	}
	instances, ok := cfg["instances"].([]any)
	if !ok {
		return true
	}
	for _, inst := range instances {
		if m, ok := inst.(map[string]any); ok {
			if on, _ := m["enabled"].(bool); on {
				return true
			}
		}
	}
	return false
}

// at walks a decoded document's mappings.
func at(doc any, keys ...string) any {
	for _, key := range keys {
		m, ok := doc.(map[string]any)
		if !ok {
			return nil
		}
		doc = m[key]
	}
	return doc
}

// resolve follows a local $ref so the test reads the definition an app's entry names.
func resolve(t *testing.T, root map[string]any, node any) map[string]any {
	t.Helper()
	for depth := 0; depth < 10; depth++ {
		m, ok := node.(map[string]any)
		if !ok {
			return nil
		}
		ref, _ := m["$ref"].(string)
		if ref == "" {
			return m
		}
		name, ok := strings.CutPrefix(ref, "#/definitions/")
		if !ok {
			t.Fatalf("schema refers to %q: only local definitions are read", ref)
		}
		node = at(root, "definitions", name)
	}
	t.Fatalf("schema has a reference loop")
	return nil
}
