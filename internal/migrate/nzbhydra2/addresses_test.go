package nzbhydra2

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

const connected = `auth:
  authType: "NONE"
downloading:
  downloaders:
  - apiKey: "{OBF}one"
    name: "sab"
    url: "http://127.0.0.1:65080/sabnzbd/"
  - name: "nzbget"
    url: "http://user:p%40ss@localhost:6789"
  - name: "gone"
    url: "http://127.0.0.1:7000/"
externalTools:
  externalTools:
  - host: "http://127.0.0.1:8989/sonarr"
    name: "Sonarr"
    nzbhydraHost: "http://127.0.0.1:5077/nzbhydra"
indexers:
- allCapsChecked: true
  categoryMapping:
    host: "http://127.0.0.1:9117"
  host: "http://127.0.0.1:9117/jackett/api/v2.0/indexers/a/results/torznab"
  name: "jackett"
- host: 'http://127.0.0.1:9696/prowlarr/3'
  name: "prowlarr"
- host: "http://127.0.0.1:7777/x?apikey=secret"
  name: "lost"
- host: "https://indexer.example.test"
  name: "outside"
- host: "https://box.example.test/jackett/api/v2.0/indexers/a/results/torznab"
  name: "by name"
- host: null
  name: "empty"
main:
  port: 5076
  updateCheckEnabled: false
  urlBase: "/nzbhydra2"
`

const connectedPlan = `
version: 2
apps:
  jackett: {kind: kubernetes, source: jackett, config: /srv/jackett, ports: [9117], paths: []}
  prowlarr: {kind: kubernetes, source: prowlarr, config: /srv/prowlarr, ports: [9696], paths: []}
  sabnzbd: {kind: kubernetes, source: sabnzbd, config: /srv/sabnzbd, ports: [65080], paths: []}
  sonarr: {kind: kubernetes, source: sonarr, config: /srv/sonarr, ports: [8989], paths: []}
  nzbhydra2: {kind: kubernetes, source: nzbhydra2, config: /srv/nzbhydra2, ports: [5077], paths: []}
  nzbget: {kind: kubernetes, source: nzbget, config: /srv/nzbget, ports: [6789], paths: []}
`

func connectedInput(t *testing.T, source string) rewrite.Input {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, configName), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := plan.Parse([]byte(connectedPlan))
	if err != nil {
		t.Fatal(err)
	}
	return rewrite.Input{App: "nzbhydra2", Dir: dir, Plan: p, Targets: map[string]rewrite.Endpoint{
		"nzbhydra2": {Host: "nzbhydra2", Port: 5076, URLBase: "/nzbhydra2"},
		"jackett":   {Host: "jackett", Port: 9117, URLBase: "/jackett"},
		"prowlarr":  {Host: "prowlarr", Port: 9696, URLBase: "/prowlarr"},
		"sabnzbd":   {Host: "sabnzbd", Port: 8080, URLBase: "/sabnzbd"},
		"sonarr":    {Host: "sonarr", Port: 8989, URLBase: "/sonarr"},
		"nzbget":    {Host: "nzbget", Port: 6789},
	}}
}

func TestAddressesFollowTheAppsTheyUse(t *testing.T) {
	for name, newline := range map[string]string{"lf": "\n", "crlf": "\r\n"} {
		t.Run(name, func(t *testing.T) {
			source := strings.ReplaceAll(connected, "\n", newline)
			in := connectedInput(t, source)
			rep, err := rewriter.Write(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.NewReplacer(
				"http://127.0.0.1:65080/sabnzbd/", "http://sabnzbd:8080/sabnzbd/",
				"http://user:p%40ss@localhost:6789", "http://user:p%40ss@nzbget:6789",
				"http://127.0.0.1:8989/sonarr", "http://sonarr:8989/sonarr",
				"http://127.0.0.1:5077/nzbhydra", "http://nzbhydra2:5076/nzbhydra2",
				"http://127.0.0.1:9117/jackett", "http://jackett:9117/jackett",
				"'http://127.0.0.1:9696/prowlarr/3'", `"http://prowlarr:9696/prowlarr/3"`,
			).Replace(source)
			raw, err := os.ReadFile(filepath.Join(in.Dir, configName))
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != want {
				t.Errorf("the file is\n%s\nwant\n%s", raw, want)
			}
			if len(rep.Left) != 3 {
				t.Fatalf("Left = %+v, want the lost indexer, the one by name and the gone downloader", rep.Left)
			}
			for i, name := range []string{`indexer "lost"`, `indexer "by name" uses https://box.example.test. If that is this server`, `downloader "gone"`} {
				if !strings.Contains(rep.Left[i].Detail, name) || strings.Contains(rep.Left[i].Detail, "secret") {
					t.Errorf("Left[%d] = %+v, want %s without its key", i, rep.Left[i], name)
				}
			}
			again, err := rewriter.Write(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if len(again.Changes) != 0 {
				t.Errorf("a second pass changed %+v", again.Changes)
			}
		})
	}
}

// The hidden addresses are what encrypt writes:
// https://github.com/theotherp/nzbhydra2/blob/v9.6.0/core/src/main/java/org/nzbhydra/config/sensitive/SensitiveDataObfuscator.java
func TestHiddenDownloaderAddressesMove(t *testing.T) {
	source := strings.NewReplacer(
		"http://127.0.0.1:65080/sabnzbd/", "{OBF}GtWlWNv4z6nyCB2Jy2baKo9VNf1yR1RMpf5i24RNspo=",
		"http://user:p%40ss@localhost:6789", "{OBF}P+mV7VOozx5lo+6HaR+5133XVLm3RaSoCdM3jN1cQYGE2v9z6VlNDQRf46blKVOo",
		"http://127.0.0.1:7000/", "{OBF}GtWlWNv4z6nyCB2Jy2baKt/Kk2ppT7km7zIakFoGq70=",
	).Replace(connected) + "notes: kept\n"
	in := connectedInput(t, source)
	rep, err := rewriter.Write(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(in.Dir, configName))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"SABnzbd's": `url: "{OBF}nziCQmfoZ9DZHDaBv75+uFzaIuYZLF5N+ybcptUchJ4="`,
		"NZBGet's":  `url: "{OBF}P+mV7VOozx5lo+6HaR+517XgOQlcXwR5PeDGjJt8eiA="`,
		"the gone":  `url: "{OBF}GtWlWNv4z6nyCB2Jy2baKt/Kk2ppT7km7zIakFoGq70="`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s address is not %s:\n%s", name, want, raw)
		}
	}
	found := false
	for _, l := range rep.Left {
		found = found || strings.Contains(l.Detail, `downloader "gone" uses http://127.0.0.1:7000`)
	}
	if !found {
		t.Errorf("Left = %+v, want the gone downloader by its real address", rep.Left)
	}
	again, err := rewriter.Write(t.Context(), in)
	if err != nil || len(again.Changes) != 0 {
		t.Errorf("a second pass changed %+v, %v", again.Changes, err)
	}
}

func TestADownloaderAddressBoxCannotReadIsReported(t *testing.T) {
	in := connectedInput(t, strings.Replace(connected, "http://127.0.0.1:65080/sabnzbd/", "{OBF}AAAAAAAAAAAAAAAAAAAAAA==", 1))
	rep, err := rewriter.Write(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range rep.Left {
		if strings.Contains(l.Detail, `can't read the address of the downloader "sab"`) && strings.Contains(l.What, `"sab"`) {
			return
		}
	}
	t.Errorf("Left = %+v, want the downloader box can't read", rep.Left)
}
