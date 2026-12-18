package plan

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// sourcePlan: the Arrs saw the library under /library and the torrent client the
// same files as /downloads, which is the case the table exists for. Paths are
// invented.
const sourcePlan = `version: 2
apps:
  qbittorrent:
    kind: kubernetes
    source: qbittorrent
    config: /srv/apps/qbittorrent
    paths:
      - from: /downloads
        to: /data/downloads
      - from: /downloads/Series
        to: /data/media/Series
  sonarr-4k:
    kind: kubernetes
    source: sonarr4k
    config: /srv/apps/sonarr4k
    paths:
      - from: /library/Downloads
        to: /data/downloads
      - from: /library/media
        to: /data/media
`

func mustParse(t *testing.T, src string) *Plan {
	t.Helper()
	p, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return p
}

func TestRewrite(t *testing.T) {
	p := mustParse(t, sourcePlan)
	root := mustParse(t, `version: 2
apps:
  qbittorrent:
    kind: kubernetes
    source: qbittorrent
    config: /srv/apps/qbittorrent
    paths:
      - from: /
        to: /data
`)
	ontoRoot := mustParse(t, `version: 2
apps:
  qbittorrent:
    kind: kubernetes
    source: qbittorrent
    config: /srv/apps/qbittorrent
    paths:
      - from: /downloads
        to: /
`)

	tests := []struct {
		name string
		plan *Plan
		app  string
		in   string
		want string
		ok   bool
	}{
		{"exact match maps to the rule's to", p, "qbittorrent", "/downloads", "/data/downloads", true},
		{"a path below the rule keeps its remainder", p, "qbittorrent", "/downloads/Movies/a.mkv", "/data/downloads/Movies/a.mkv", true},
		{"a longer prefix wins", p, "qbittorrent", "/downloads/Series/Show/e01.mkv", "/data/media/Series/Show/e01.mkv", true},
		{"a prefix that is not a whole segment does not match", p, "qbittorrent", "/downloads2/a.mkv", "/downloads2/a.mkv", false},
		{"a longer name sharing the prefix does not match", p, "qbittorrent", "/downloads-old/a.mkv", "/downloads-old/a.mkv", false},
		{"a trailing slash survives", p, "qbittorrent", "/downloads/", "/data/downloads/", true},
		{"a trailing slash survives a longer rule", p, "qbittorrent", "/downloads/Series/", "/data/media/Series/", true},
		{"the remainder is not cleaned", p, "qbittorrent", "/downloads//Movies//a.mkv", "/data/downloads//Movies//a.mkv", true},
		{"a relative path follows its root", p, "qbittorrent", "Movies/a.mkv", "Movies/a.mkv", true},
		{"an empty path stays empty", p, "qbittorrent", "", "", true},
		{"an absolute path with no rule is a gap", p, "qbittorrent", "/mnt/other/a.mkv", "/mnt/other/a.mkv", false},
		{"an app's table is its own", p, "sonarr-4k", "/downloads/Movies/a.mkv", "/downloads/Movies/a.mkv", false},
		{"another app's rule applies to its own paths", p, "sonarr-4k", "/library/Downloads/Movies/a.mkv", "/data/downloads/Movies/a.mkv", true},
		{"an unknown app covers nothing absolute", p, "radarr", "/data/downloads/a.mkv", "/data/downloads/a.mkv", false},
		{"an unknown app passes a relative path through", p, "radarr", "a.mkv", "a.mkv", true},
		{"a rule on the filesystem root covers everything", root, "qbittorrent", "/srv/a.mkv", "/data/srv/a.mkv", true},
		{"a rule on the root maps the root itself", root, "qbittorrent", "/", "/data", true},
		{"a rule on the root keeps a trailing slash", root, "qbittorrent", "/srv/", "/data/srv/", true},
		{"a rule onto the root does not double the separator", ontoRoot, "qbittorrent", "/downloads/a.mkv", "/a.mkv", true},
		{"a rule onto the root maps the directory itself", ontoRoot, "qbittorrent", "/downloads", "/", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := tt.plan.Rewrite(tt.app, tt.in)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("Rewrite(%q, %q) = (%q, %v), want (%q, %v)", tt.app, tt.in, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestParseCleansPaths(t *testing.T) {
	p := mustParse(t, `version: 2
apps:
  qbittorrent:
    kind: kubernetes
    source: qbittorrent
    config: /srv/apps/qbittorrent
    paths:
      - from: /downloads/
        to: /data//downloads
      - from: /downloads/Series/../Series
        to: /data/media/
`)
	paths := p.Apps["qbittorrent"].Paths
	if got, want := paths[0].From, "/downloads"; got != want {
		t.Errorf("from = %q, want %q", got, want)
	}
	if got, want := paths[0].To, "/data/downloads"; got != want {
		t.Errorf("to = %q, want %q", got, want)
	}
	if got, want := paths[1].From, "/downloads/Series"; got != want {
		t.Errorf("from = %q, want %q", got, want)
	}
	if got, want := paths[1].To, "/data/media"; got != want {
		t.Errorf("to = %q, want %q", got, want)
	}
}

// digest is a fingerprint a fixture tree could have: 64 lower-case hex digits.
const digest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// bulkBlock is the record of a tree a snapshot left on the host.
func bulkBlock(path string) string {
	return `    bulk:
      path: ` + path + `
      bytes: 4096
      files: 2
      fingerprint: ` + digest + `
`
}

// referencePlan is a plan naming Plex with the given carry and record.
func referencePlan(carry, bulk string) string {
	return `version: 2
apps:
  plex:
    kind: kubernetes
    source: plex
    config: /srv/apps/plex
    carry: ` + carry + `
` + bulk + `    paths: []
`
}

// TestParseReadsACarryByReference: the record of a tree a snapshot left where it
// read it survives the file, so a run can copy it from there.
func TestParseReadsACarryByReference(t *testing.T) {
	p := mustParse(t, referencePlan(CarryReference, bulkBlock("/srv/apps/plex")))
	app := p.Apps["plex"]
	if app.Carry != CarryReference {
		t.Fatalf("carry = %q, want %q", app.Carry, CarryReference)
	}
	want := Reference{Path: "/srv/apps/plex", Bytes: 4096, Files: 2, Fingerprint: digest}
	if app.Bulk == nil || *app.Bulk != want {
		t.Fatalf("bulk = %+v, want %+v", app.Bulk, want)
	}
	// It is a file an operator may edit and apply reads: it has to read back as
	// itself, or a record would silently become a different one.
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(raw)
	if err != nil {
		t.Fatalf("the plan does not read back: %v\n%s", err, raw)
	}
	if !reflect.DeepEqual(p, back) {
		t.Errorf("the plan read back as %+v", back)
	}
}

// TestABulkIsOnlyARecordWhenTheSnapshotLeftTheTreeBehind: the record and the
// carry value are one decision, so neither half on its own is a plan.
func TestABulkIsOnlyARecordWhenTheSnapshotLeftTheTreeBehind(t *testing.T) {
	if CarryReference == CarryFull || CarryReference == CarryMinimal {
		t.Fatal("the carries by reference and by bytes are one value")
	}
	if _, err := Parse([]byte(referencePlan(CarryReference, bulkBlock("/srv/apps/plex")))); err != nil {
		t.Fatalf("a carry by reference with a record was refused: %v", err)
	}
}

func TestParseReadsTheDocumentedShape(t *testing.T) {
	p := mustParse(t, sourcePlan)
	if p.Version != Version {
		t.Errorf("version = %d, want %d", p.Version, Version)
	}
	app, ok := p.Apps["sonarr-4k"]
	if !ok {
		t.Fatalf("apps = %v, want an entry for sonarr-4k", p.appNames())
	}
	if app.Source != "sonarr4k" || app.Config != "/srv/apps/sonarr4k" {
		t.Errorf("app = %+v, want the source name and config directory from the file", app)
	}
	if len(app.Paths) != 2 {
		t.Errorf("paths = %v, want the two rules from the file", app.Paths)
	}
}

func TestParseRefusals(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "a newer version",
			src:  "version: 4\napps: {}\n",
			want: "version 4: this box reads version 3; the plan is from a newer box, so update box with `box update`",
		},
		{
			name: "a version 1 plan names the way forward",
			src:  "version: 1\napps: {}\n",
			want: "re-run `box migrate discover`",
		},
		{
			name: "a missing version",
			src:  "apps: {}\n",
			want: "version 0: this box reads version 3",
		},
		{
			name: "an unknown key at the top",
			src:  "version: 2\napps: {}\nports: {}\n",
			want: "ports",
		},
		{
			name: "an unknown key in an app",
			src:  "version: 2\napps:\n  q:\n    kind: kubernetes\n    source: q\n    config: /srv/q\n    path: []\n",
			want: "path",
		},
		{
			name: "an unknown key in a rule",
			src:  "version: 2\napps:\n  q:\n    kind: kubernetes\n    source: q\n    config: /srv/q\n    paths:\n      - from: /a\n        to: /b\n        prefix: true\n",
			want: "prefix",
		},
		{
			name: "a relative from",
			src:  "version: 2\napps:\n  q:\n    kind: kubernetes\n    source: q\n    config: /srv/q\n    paths:\n      - from: downloads\n        to: /data/downloads\n",
			want: `apps.q: from "downloads" is not an absolute path`,
		},
		{
			name: "a relative to",
			src:  "version: 2\napps:\n  q:\n    kind: kubernetes\n    source: q\n    config: /srv/q\n    paths:\n      - from: /downloads\n        to: data/downloads\n",
			want: `apps.q: to "data/downloads" is not an absolute path`,
		},
		{
			name: "an empty from",
			src:  "version: 2\napps:\n  q:\n    kind: kubernetes\n    source: q\n    config: /srv/q\n    paths:\n      - from: \"\"\n        to: /data/downloads\n",
			want: `apps.q: from "" is not an absolute path`,
		},
		{
			name: "the same from twice",
			src:  "version: 2\napps:\n  q:\n    kind: kubernetes\n    source: q\n    config: /srv/q\n    paths:\n      - from: /downloads\n        to: /a\n      - from: /downloads\n        to: /b\n",
			want: `apps.q: from "/downloads" appears twice`,
		},
		{
			name: "the same directory spelled twice",
			src:  "version: 2\napps:\n  q:\n    kind: kubernetes\n    source: q\n    config: /srv/q\n    paths:\n      - from: /downloads\n        to: /a\n      - from: /downloads/\n        to: /b\n",
			want: `apps.q: from "/downloads" appears twice`,
		},
		{
			name: "an empty file",
			src:  "",
			want: "is empty",
		},
		{
			name: "a second document",
			src:  "version: 2\napps: {}\n---\nversion: 2\n",
			want: "more than one YAML document",
		},
		{
			name: "apps that are not a map",
			src:  "version: 2\napps: []\n",
			want: "cannot unmarshal !!seq",
		},
		{
			name: "a carry by reference with nothing recorded",
			src:  referencePlan("reference", ""),
			want: "apps.plex: carry \"reference\" needs bulk",
		},
		{
			name: "a bulk beside the bytes travelling",
			src:  referencePlan("full", bulkBlock("/srv/apps/plex")),
			want: `apps.plex: bulk records a tree the snapshot left on the host, and only carry "reference" reads it`,
		},
		{
			name: "a bulk at a relative path",
			src:  referencePlan("reference", bulkBlock("srv/apps/plex")),
			want: "apps.plex: bulk path \"srv/apps/plex\" is not an absolute path",
		},
		{
			name: "a bulk with negative bytes",
			src: referencePlan("reference", `    bulk:
      path: /srv/apps/plex
      bytes: -1
      files: 2
      fingerprint: `+digest+`
`),
			want: "apps.plex: bulk bytes -1 is not a count",
		},
		{
			name: "a bulk without a fingerprint",
			src: referencePlan("reference", `    bulk:
      path: /srv/apps/plex
      bytes: 4096
      files: 2
`),
			want: "apps.plex: bulk fingerprint is missing",
		},
		{
			name: "a bulk whose fingerprint is not a digest",
			src: referencePlan("reference", `    bulk:
      path: /srv/apps/plex
      bytes: 4096
      files: 2
      fingerprint: not-a-digest
`),
			want: `apps.plex: bulk fingerprint "not-a-digest"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.src))
			if err == nil {
				t.Fatalf("Parse(%q) accepted a plan it should refuse", tt.src)
			}
			var perr *Error
			if !errors.As(err, &perr) {
				t.Fatalf("error is %T, want *plan.Error: %v", err, err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %q, want it to name %q", err, tt.want)
			}
		})
	}
}

func TestParseNamesEveryProblemAtOnce(t *testing.T) {
	_, err := Parse([]byte(`version: 2
apps:
  q:
    kind: kubernetes
    source: q
    config: /srv/q
    paths:
      - from: downloads
        to: data/downloads
`))
	if err == nil {
		t.Fatal("Parse accepted a plan with three problems")
	}
	var perr *Error
	if !errors.As(err, &perr) {
		t.Fatalf("error is %T, want *plan.Error: %v", err, err)
	}
	if len(perr.Problems) != 2 {
		t.Fatalf("problems = %v, want both relative paths", perr.Problems)
	}
	for _, want := range []string{`from "downloads"`, `to "data/downloads"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to name %q", err, want)
		}
	}
}

func TestLoadNamesTheFile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "plan.yaml")
	if err := os.WriteFile(name, []byte("version: 4\napps: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(name)
	if err == nil {
		t.Fatal("Load accepted version 4")
	}
	if !strings.Contains(err.Error(), "plan "+name+": version 4") {
		t.Fatalf("error = %q, want it to name the file and the version", err)
	}
}

func TestLoadReadsAFile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "plan.yaml")
	if err := os.WriteFile(name, []byte(sourcePlan), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(name)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := p.Apps["qbittorrent"]; !ok {
		t.Errorf("apps = %v, want qbittorrent", p.appNames())
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "absent.yaml"))
	if err == nil || !strings.Contains(err.Error(), "read plan") {
		t.Fatalf("error = %v, want a read failure", err)
	}
}
