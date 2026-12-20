package plan

import (
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const v2DataPlan = `version: 2
data:
  root: /srv/library
  downloads: Downloads
  media: library
  folders:
    - from: TV
      to: tv
apps:
  qbittorrent:
    kind: kubernetes
    source: qbittorrent
    config: /srv/apps/qbittorrent
    category: tv
    paths: []
`

const v3DataPlan = `version: 3
data:
  - root: /tank
    downloads: library/Downloads
    media: library/library
    why: the data root is /tank, not /tank/library, because qbittorrent stored /downloads
    folders:
      - from: TV
        to: tv
  - root: /mnt/disk2
    mount: disk2
apps:
  qbittorrent:
    kind: kubernetes
    source: qbittorrent
    config: /srv/apps/qbittorrent
    category: tv
    paths: []
`

func TestParseConvertsV2DataToAOneEntryList(t *testing.T) {
	p := mustParse(t, v2DataPlan)
	if p.Version != Version {
		t.Fatalf("version = %d, want %d", p.Version, Version)
	}
	want := []Data{{
		Root:      "/srv/library",
		Downloads: "Downloads",
		Media:     "library",
		Folders:   []MediaFolder{{From: "TV", To: "tv"}},
	}}
	if !reflect.DeepEqual(p.Data, want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
	// The file writes the new shape.
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "version: 3\n") {
		t.Errorf("the plan wrote an old version:\n%s", raw)
	}
}

func TestV3DataRoundTrips(t *testing.T) {
	p := mustParse(t, v3DataPlan)
	if len(p.Data) != 2 {
		t.Fatalf("data = %#v, want two entries", p.Data)
	}
	if p.Data[0].Mount != "" || p.Data[1].Mount != "disk2" || p.Data[1].Root != "/mnt/disk2" {
		t.Fatalf("data = %#v", p.Data)
	}
	if p.Data[0].Downloads != "library/Downloads" || p.Data[0].Media != "library/library" {
		t.Fatalf("primary = %#v, want nested paths", p.Data[0])
	}
	if !strings.Contains(p.Data[0].Why, "not /tank/library") {
		t.Errorf("why = %q", p.Data[0].Why)
	}
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(raw)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, raw)
	}
	if !reflect.DeepEqual(p, back) {
		t.Fatalf("plan changed on the way through the file:\n%s", raw)
	}
}

func TestV3ChecksEveryDataRule(t *testing.T) {
	apps := "apps:\n  q:\n    kind: kubernetes\n    source: q\n    config: /srv/q\n"
	tests := []struct{ name, data, want string }{
		{"no primary", "data:\n  - {root: /srv/a, mount: a}\n", "exactly one data entry must have no mount"},
		{"two primaries", "data:\n  - {root: /srv/a}\n  - {root: /srv/b}\n", "exactly one primary"},
		{"a mount name twice", "data:\n  - {root: /srv/a}\n  - {root: /mnt/b, mount: b}\n  - {root: /mnt/c, mount: b}\n", `mount "b" appears twice`},
		{"an invalid mount name", "data:\n  - {root: /srv/a}\n  - {root: /mnt/b, mount: HDD}\n", "lowercase letters, digits and dashes"},
		{"a contract mount name", "data:\n  - {root: /srv/a}\n  - {root: /mnt/b, mount: media}\n", "data contract's directories"},
		{"downloads on an extra root", "data:\n  - {root: /srv/a}\n  - {root: /mnt/b, mount: b, downloads: torrents}\n", "only on the primary"},
		{"folders on an extra root", "data:\n  - {root: /srv/a}\n  - {root: /mnt/b, mount: b, folders: [{from: TV, to: tv}]}\n", "only on the primary"},
		{"a root inside another", "data:\n  - {root: /srv/a}\n  - {root: /srv/a/b, mount: b}\n", "is inside"},
		{"a root that is /", "data:\n  - {root: /}\n", "root is /"},
		{"a root that is /home", "data:\n  - {root: /home}\n", "system directory"},
		{"an extra root that is /var", "data:\n  - {root: /srv/a}\n  - {root: /var, mount: v}\n", "system directory"},
		{"a relative root", "data:\n  - {root: srv/a}\n", "not an absolute path"},
		{"a data list in v2", "data:\n  - {root: /srv/a}\n", "version 2 writes one data root"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := "version: 3\n" + tt.data + apps
			if strings.Contains(tt.name, "in v2") {
				src = "version: 2\n" + tt.data + apps
			}
			err := func() error {
				_, err := Parse([]byte(src))
				return err
			}()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Parse error = %v, want %q", err, tt.want)
			}
		})
	}
	// A single home under /home is not the system tree itself.
	if _, err := Parse([]byte("version: 3\ndata:\n  - {root: /home/alice/library}\n" + apps)); err != nil {
		t.Errorf("a data root under /home was refused: %v", err)
	}
}

func TestV3AllowsNestedDownloadsAndMedia(t *testing.T) {
	src := "version: 3\ndata:\n  - {root: /tank, downloads: library/Downloads, media: library/media}\n" + "apps: {}\n"
	p, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("nested downloads and media: %v", err)
	}
	if got := p.PrimaryData().Renames(); !reflect.DeepEqual(got, [][2]string{{"library/Downloads", "downloads"}, {"library/media", "media"}}) {
		t.Fatalf("Renames() = %v", got)
	}
}

func TestNewerPlanNamesTheWritingBox(t *testing.T) {
	_, err := ParseWithBox([]byte("version: 4\napps: {}\n"), "1.2.3")
	if err == nil {
		t.Fatal("a newer plan was accepted")
	}
	for _, want := range []string{"version 4: this box reads version 3", "newer box", "1.2.3", "box update"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
}

// A version 2 plan could leave data empty or null for no data root; both still
// read as a plan with no data.
func TestV2PlanWithEmptyDataReads(t *testing.T) {
	for _, src := range []string{
		"version: 2\ndata:\napps: {}\n",
		"version: 2\ndata: null\napps: {}\n",
	} {
		p, err := Parse([]byte(src))
		if err != nil {
			t.Errorf("Parse(%q) = %v, want no data root", src, err)
			continue
		}
		if len(p.Data) != 0 {
			t.Errorf("Parse(%q).Data = %#v, want empty", src, p.Data)
		}
	}
}
