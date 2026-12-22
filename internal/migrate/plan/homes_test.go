package plan

import (
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const homeMovesPlan = `version: 3
data:
  - root: /srv/s5n/alice/data
    downloads: downloads
    media: media
homeMoves:
  - from: /home/alice/torrents/qbittorrent
    to: /srv/s5n/alice/data/downloads/qbittorrent
  - from: /home/alice/Media
    to: /srv/s5n/alice/data/media
apps:
  qbittorrent:
    kind: swizzin
    source: qbittorrent
    config: /home/alice/.config/qBittorrent
    paths:
      - from: /home/alice/torrents/qbittorrent
        to: /data/downloads/qbittorrent
      - from: /home/alice/Media
        to: /data/media
`

func TestHomeMovesRoundTripInVersion3(t *testing.T) {
	p := mustParse(t, homeMovesPlan)
	if p.Version != Version {
		t.Fatalf("version = %d, want %d", p.Version, Version)
	}
	want := []HomeMove{
		{From: "/home/alice/torrents/qbittorrent", To: "/srv/s5n/alice/data/downloads/qbittorrent"},
		{From: "/home/alice/Media", To: "/srv/s5n/alice/data/media"},
	}
	if !reflect.DeepEqual(p.HomeMoves, want) {
		t.Fatalf("homeMoves = %#v, want %#v", p.HomeMoves, want)
	}
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "homeMoves:\n") {
		t.Fatalf("marshaled plan omits homeMoves:\n%s", raw)
	}
	back, err := Parse(raw)
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, raw)
	}
	if !reflect.DeepEqual(p, back) {
		t.Fatalf("plan changed on the way through the file:\n%s", raw)
	}
}

func TestHomeMovesAreOptional(t *testing.T) {
	p := mustParse(t, v3DataPlan)
	if len(p.HomeMoves) != 0 {
		t.Fatalf("homeMoves = %#v, want absent", p.HomeMoves)
	}
}

func TestHomeMovesValidation(t *testing.T) {
	head := "version: 3\n"
	data := "data:\n  - root: /srv/s5n/alice/data\n"
	apps := "apps:\n  q:\n    kind: swizzin\n    source: q\n    config: /home/alice/.config/q\n    paths:\n"
	rule := func(from, to string) string {
		return apps + "      - {from: " + from + ", to: " + to + "}\n"
	}
	tests := []struct {
		name, body, want string
	}{
		{
			"from is the home itself",
			data + "homeMoves:\n  - {from: /home/alice, to: /srv/s5n/alice/data/x}\n" + rule("/home/alice/torrents", "/data/torrents"),
			"not strictly under a passwd login home",
		},
		{
			"from is outside a home",
			data + "homeMoves:\n  - {from: /srv/torrents, to: /srv/s5n/alice/data/x}\n" + rule("/srv/torrents", "/data/downloads"),
			"not strictly under a passwd login home",
		},
		{
			"from is a dotfile directory",
			data + "homeMoves:\n  - {from: /home/alice/.config, to: /srv/s5n/alice/data/config}\n" + rule("/home/alice/.config", "/data/config"),
			"never moved",
		},
		{
			"from is not absolute",
			data + "homeMoves:\n  - {from: home/alice/torrents, to: /srv/s5n/alice/data/x}\n" + rule("/home/alice/torrents", "/data/downloads"),
			"not an absolute path",
		},
		{
			"to is outside the data root",
			data + "homeMoves:\n  - {from: /home/alice/torrents, to: /srv/elsewhere/torrents}\n" + rule("/home/alice/torrents", "/data/downloads"),
			"not under the plan's data root",
		},
		{
			"to is the data root",
			data + "homeMoves:\n  - {from: /home/alice/torrents, to: /srv/s5n/alice/data}\n" + rule("/home/alice/torrents", "/data/downloads"),
			"is the data root itself",
		},
		{
			"to is a system root",
			"homeMoves:\n  - {from: /home/alice/torrents, to: /home}\n" + "\n" + rule("/home/alice/torrents", "/data/downloads"),
			"needs a primary data entry",
		},
		{
			"duplicate from",
			data + "homeMoves:\n  - {from: /home/alice/torrents, to: /srv/s5n/alice/data/a}\n  - {from: /home/alice/torrents, to: /srv/s5n/alice/data/b}\n" + rule("/home/alice/torrents", "/data/downloads/a"),
			"is also homeMoves",
		},
		{
			"duplicate to",
			data + "homeMoves:\n  - {from: /home/alice/a, to: /srv/s5n/alice/data/x}\n  - {from: /home/alice/b, to: /srv/s5n/alice/data/x}\n" + rule("/home/alice/a", "/data/x"),
			"is also homeMoves",
		},
		{
			"nested sources",
			data + "homeMoves:\n  - {from: /home/alice/torrents, to: /srv/s5n/alice/data/downloads}\n  - {from: /home/alice/torrents/qbittorrent, to: /srv/s5n/alice/data/downloads/qbittorrent}\n" + rule("/home/alice/torrents", "/data/downloads"),
			"contains homeMoves",
		},
		{
			"rule is not covered by a move",
			data + "homeMoves:\n  - {from: /home/alice/a, to: /srv/s5n/alice/data/x}\n" + rule("/home/alice/a", "/data/x") + "      - {from: /home/alice/other, to: /data/downloads}\n",
			"no homeMoves entry covers it",
		},
		{
			"rule target disagrees with the move",
			data + "homeMoves:\n  - {from: /home/alice/a, to: /srv/s5n/alice/data/x}\n" + rule("/home/alice/a", "/data/downloads"),
			"does not follow homeMoves",
		},
		{
			"move has no covering rule",
			data + "homeMoves:\n  - {from: /home/alice/a, to: /srv/s5n/alice/data/x}\n" + rule("/config", "/config"),
			"no app path rule starts at the moved tree",
		},
		{
			"rule maps into a home",
			data + "homeMoves:\n  - {from: /home/alice/a, to: /srv/s5n/alice/data/x}\n" + rule("/home/alice/a", "/home/alice/elsewhere"),
			"maps into a login home",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(head + tt.body))
			if err == nil {
				t.Fatal("plan parsed, want a refusal")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestHomeMoveRulesAllowConfigMappingUnderHome: rTorrent's session directory
// lives under the login home and maps into the config root, not into the moved
// data, so it is not a homeMoves rule.
func TestHomeMoveRulesAllowConfigMappingUnderHome(t *testing.T) {
	src := `version: 3
data:
  - root: /srv/s5n/alice/data
    downloads: downloads
    media: media
homeMoves:
  - from: /home/alice/torrents
    to: /srv/s5n/alice/data/downloads
apps:
  rtorrent:
    kind: swizzin
    source: rtorrent
    config: /home/alice/.rtorrent.rc
    paths:
      - {from: /config, to: /config}
      - {from: /home/alice/torrents, to: /data/downloads}
      - {from: /home/alice/.session, to: /config/sessions}
`
	if _, err := Parse([]byte(src)); err != nil {
		t.Fatalf("config mapping under the login home refused: %v", err)
	}
}

func TestHomeMoveRulesRejectStaleHomeDataRule(t *testing.T) {
	src := `version: 3
data:
  - root: /srv/s5n/alice/data
    downloads: downloads
    media: media
homeMoves:
  - from: /home/alice/torrents
    to: /srv/s5n/alice/data/downloads
apps:
  rtorrent:
    kind: swizzin
    source: rtorrent
    config: /home/alice/.rtorrent.rc
    paths:
      - {from: /config, to: /config}
      - {from: /home/alice/torrents, to: /data/downloads}
      - {from: /home/alice/other, to: /data/downloads/other}
`
	if _, err := Parse([]byte(src)); err == nil || !strings.Contains(err.Error(), "no homeMoves entry covers it") {
		t.Fatalf("stale home data rule = %v, want the homeMoves coverage refusal", err)
	}
}

func TestHomeMoveRejectsUnsafeTargetByHomeGuard(t *testing.T) {
	// A target under a home marker directory is refused by the shared home guard.
	src := "version: 3\ndata:\n  - root: /srv/s5n/alice/data\nhomeMoves:\n  - {from: /home/alice/a, to: /srv/.ssh/a}\napps:\n  q:\n    kind: swizzin\n    source: q\n    config: /home/alice/.config/q\n    paths:\n      - {from: /home/alice/a, to: /data/a}\n"
	_, err := Parse([]byte(src))
	if err == nil || !strings.Contains(err.Error(), ".ssh") {
		t.Fatalf("Parse = %v, want the home-guard refusal", err)
	}
}

func TestHomeMovePathRuleGenerationShapes(t *testing.T) {
	// A child rule under a moved tree maps to move.To plus the child's remainder.
	src := strings.Replace(homeMovesPlan, "    media: media\n", "    media: media\n    folders:\n      - {from: Movies, to: media}\n", 1)
	src = strings.Replace(src, "    config: /home/alice/.config/qBittorrent\n", "    config: /home/alice/.config/qBittorrent\n    category: media\n", 1)
	src = strings.Replace(src,
		"      - from: /home/alice/Media\n        to: /data/media\n",
		"      - from: /home/alice/Media\n        to: /data/media\n      - from: /home/alice/Media/Movies\n        to: /data/media/media\n", 1)
	p := mustParse(t, src)
	if got, ok := p.Rewrite("qbittorrent", "/home/alice/Media/Movies/x.mkv"); !ok || got != "/data/media/media/x.mkv" {
		t.Fatalf("Rewrite = %q, %v; want /data/media/media/x.mkv", got, ok)
	}
}

func TestHomeMoveRulesRenameMediaFoldersOnlyUnderMedia(t *testing.T) {
	const base = `version: 3
data:
  - root: /srv/s5n/alice/data
    downloads: downloads
    media: media
    folders:
      - {from: TV, to: tv}
homeMoves:
  - {from: /home/alice/torrents, to: /srv/s5n/alice/data/downloads/torrents}
  - {from: /home/alice/Media, to: /srv/s5n/alice/data/media}
apps:
  q:
    kind: swizzin
    source: q
    config: /home/alice/.config/q
    category: tv
    paths:
      - {from: /home/alice/torrents, to: /data/downloads/torrents}
      - {from: /home/alice/torrents/TV, to: /data/downloads/torrents/TV}
      - {from: /home/alice/Media, to: /data/media}
      - {from: /home/alice/Media/TV, to: /data/media/tv}
`
	if _, err := Parse([]byte(base)); err != nil {
		t.Errorf("valid downloads child rule TV->TV refused: %v", err)
	}
	renamed := strings.Replace(base, "to: /data/downloads/torrents/TV", "to: /data/downloads/torrents/tv", 1)
	if _, err := Parse([]byte(renamed)); err == nil {
		t.Error("downloads child rule TV->tv accepted, applying a media category rename under downloads")
	}
}

func TestHomeMoveTargetEqualToAnotherSourceIsRefused(t *testing.T) {
	const src = `version: 3
data:
  - root: /home/alice/data
homeMoves:
  - {from: /home/alice/a, to: /home/alice/data/x}
  - {from: /home/alice/data/x, to: /home/alice/data/y}
apps:
  q:
    kind: swizzin
    source: q
    config: /home/alice/.config/q
    paths:
      - {from: /home/alice/a, to: /data/x}
      - {from: /home/alice/data/x, to: /data/y}
`
	if _, err := Parse([]byte(src)); err == nil {
		t.Fatal("a move target equal to another move's source was accepted")
	}
}

func TestHomeMoveRuleFromChosenSeedboxRootNeedsNoMove(t *testing.T) {
	const src = `version: 3
data:
  - root: /home/s5n/alice/data
apps:
  q:
    kind: swizzin
    source: q
    config: /home/alice/.config/q
    paths:
      - {from: /home/s5n/alice/data/downloads/already, to: /data/downloads/already}
`
	if _, err := Parse([]byte(src)); err != nil {
		t.Fatalf("rule under the chosen /home/s5n tree refused: %v", err)
	}
}

func TestAPathInTheHomeThatWontMoveIsRefusedInPlainWords(t *testing.T) {
	src := `version: 3
data:
  - root: /srv/s5n/alice/data
    downloads: downloads
homeMoves:
  - from: /home/alice/torrents
    to: /srv/s5n/alice/data/downloads
apps:
  qbittorrent:
    kind: swizzin
    source: qbittorrent
    config: /home/alice/.config/qBittorrent
    paths:
      - {from: /config, to: /config}
      - {from: /home/alice/torrents, to: /data/downloads}
      - {from: /home/alice/linux-isos, to: /home/alice/linux-isos, default: true}
`
	_, err := Parse([]byte(src))
	if err == nil || !strings.Contains(err.Error(), "qbittorrent uses /home/alice/linux-isos") {
		t.Fatalf("Parse = %v, want the folder named", err)
	}
}
