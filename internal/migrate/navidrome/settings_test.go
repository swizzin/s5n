package navidrome

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

const oldSettings = `MusicFolder = "/music"
Port = "4533"
Address = "127.0.0.1"
BaseUrl = "/navidrome"
TLSCert = '/etc/ssl/me.crt'
tlskey = "/etc/ssl/me.key" # mine
ReverseProxyWhitelist = "0.0.0.0/0"
ND_LOGFILE = "/home/alice/nd.log"
Scanner.Schedule = "@every 1h"
Backup.Path = "/home/alice/backups"
ArtistImageFolder = "/music/Artists"
TLSKey = """
/gone.key"""
UIWelcomeMessage = """
Port = not a setting
"""
# Port = a comment

[Jukebox]
Devices = [
  ["TLSCert"],
]
Enabled = true

[LastFM]
ApiKey = "keep-me"
Port = "keep-me-too"

[Plugins]
Enabled = true
Folder = "/home/alice/plugins"

[ExtAuth]
TrustedSources = "0.0.0.0/0"
LogoutURL = "https://example.com"
`

const newSettings = `Scanner.Schedule = "@every 1h"
Backup.Path = "/config/backups"
ArtistImageFolder = "/data/media/music/Artists"
UIWelcomeMessage = """
Port = not a setting
"""
# Port = a comment

[Jukebox]
Devices = [
  ["TLSCert"],
]
Enabled = true

[LastFM]
ApiKey = "keep-me"
Port = "keep-me-too"

[Plugins]
Enabled = true

[ExtAuth]
LogoutURL = "https://example.com"
`

func TestTheSettingsFileKeepsOnlyWhatWorksOnBox(t *testing.T) {
	dir := stage(t)
	at := filepath.Join(dir, settingsFile)
	if err := os.WriteFile(at, []byte(oldSettings), 0o640); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "navidrome", Dir: dir, Plan: planFor(t)}
	checked, err := rewriterFor().Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if got, _ := os.ReadFile(at); string(got) != oldSettings {
		t.Error("Check changed the settings file")
	}
	wrote, err := rewriterFor().Write(context.Background(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(checked.Changes) == 0 || len(checked.Changes) != len(wrote.Changes) {
		t.Errorf("Check reported %v and Write %v", checked.Changes, wrote.Changes)
	}
	got, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != newSettings {
		t.Errorf("settings are:\n%s\nwant:\n%s", got, newSettings)
	}
	if info, _ := os.Stat(at); info.Mode().Perm() != 0o640 {
		t.Errorf("mode is %v, want 0640", info.Mode().Perm())
	}
	again, err := rewriterFor().Check(context.Background(), in)
	if err != nil {
		t.Fatalf("second Check: %v", err)
	}
	for _, c := range again.Changes {
		if c.File == settingsFile {
			t.Errorf("a second pass still changes %+v", c)
		}
	}
}

func TestAnInlineTableOfFoldersIsRemoved(t *testing.T) {
	got, _ := rewriteSettings([]byte("Backup = { Path = \"/x\", Count = 3 }\nLogLevel = \"debug\"\n"), func(string) (string, bool) { return "", false })
	if strings.TrimSpace(string(got)) != `LogLevel = "debug"` {
		t.Errorf("settings are %q", got)
	}
}
