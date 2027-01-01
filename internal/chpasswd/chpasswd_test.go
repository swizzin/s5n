package chpasswd

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/release"
)

type secret struct {
	data map[string]string
	stop string
}

func (s *secret) Get(_ context.Context, key string) (string, error) { return s.data[key], nil }

func (s *secret) Change(ctx context.Context, set map[string]string, drop ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := set[s.stop]; ok && s.stop != "" {
		return errors.New("stopped")
	}
	maps.Copy(s.data, set)
	for _, key := range drop {
		delete(s.data, key)
	}
	return nil
}

type servers struct {
	passwords map[string]string
	down      map[string]bool
}

func (s servers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	app, route, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	text := func(key string) string { v, _ := body[key].(string); return v }
	if s.down[app] {
		http.Error(w, "", http.StatusBadGateway)
		return
	}
	check := func(ok bool, answer string) {
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(answer))
	}
	switch {
	case app == appJellyfin && route == "Users/AuthenticateByName":
		check(text("Username") == boxAccount && text("Pw") == "boxs-own", `{"AccessToken":"t"}`)
	case app == appJellyfin && route == "Users":
		_, _ = w.Write([]byte(`[{"Id":"1","Name":"Alice"}]`))
	case app == appJellyfin && route == "Users/1/Password":
		s.passwords[app] = text("NewPw")
		w.WriteHeader(http.StatusNoContent)
	case app == appEmby && route == "emby/Users/AuthenticateByName":
		check(text("Pw") == s.passwords[app], `{"AccessToken":"t","User":{"Id":"1"}}`)
	case app == appEmby && route == "emby/Users/1/Password":
		s.passwords[app] = text("NewPw")
		w.WriteHeader(http.StatusNoContent)
	case app == appNavidrome && route == "navidrome/auth/login":
		check(text("password") == s.passwords[app], `{"id":"1","token":"t"}`)
	case app == appNavidrome && route == "navidrome/api/user/1" && r.Method == http.MethodGet:
		_, _ = w.Write([]byte(`{"id":"1","userName":"alice","isAdmin":true}`))
	case app == appNavidrome && route == "navidrome/api/user/1":
		if text("currentPassword") != s.passwords[app] || body["isAdmin"] != true {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.passwords[app] = text("password")
		_, _ = w.Write([]byte(`{}`))
	case app == appCalibreWeb && route == "opds":
		_, got, _ := r.BasicAuth()
		check(got == s.passwords[app], "")
	default:
		http.NotFound(w, r)
	}
}

const old, next = "the-old-one", "the-new-one"

func newBox(t *testing.T, names ...string) (Box, *secret, servers) {
	t.Helper()
	s := servers{passwords: map[string]string{}, down: map[string]bool{}}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	values := map[string]any{}
	for _, name := range names {
		s.passwords[name] = old
		values[name] = map[string]any{"enabled": true, "thinClient": map[string]any{"enabled": true}}
	}
	on, off := release.AppAccounts(map[string]any{"apps": values})
	keys := &secret{data: map[string]string{release.SharedPasswordKey: old, boxAccountKey: "boxs-own"}}
	config := t.TempDir()
	b := Box{
		Secret: keys, Accounts: on, Off: off, Login: "alice",
		URL:  func(app string) string { return server.URL + "/" + app },
		HTTP: server.Client(), Config: config, UID: os.Getuid(), VerifyFor: 20 * time.Millisecond, Poll: 5 * time.Millisecond,
	}
	for _, a := range b.Accounts {
		keys.data[a.Key] = old
	}
	b.Restart = func(_ context.Context, app string) error {
		got := keys.data[map[string]string{appCalibreWeb: "calibre-web-user-password", appDeluge: "deluge-thin-client-password"}[app]]
		if app == appDeluge {
			return os.WriteFile(filepath.Join(config, app, "auth"), []byte("localclient:x:10\nalice:"+got+":10\n"), 0o600)
		}
		if _, err := os.Stat(filepath.Join(config, app, release.PasswordMarker)); err != nil {
			s.passwords[app] = got
		}
		return nil
	}
	for _, app := range []string{appCalibreWeb, appDeluge} {
		if err := os.Mkdir(filepath.Join(config, app), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return b, keys, s
}

func TestEveryAppGetsTheNewPassword(t *testing.T) {
	b, keys, s := newBox(t, appJellyfin, appEmby, appNavidrome, appCalibreWeb, appDeluge)
	dir := filepath.Join(b.Config, appCalibreWeb)
	for file, text := range map[string]string{release.PasswordMarker: release.CarriedPassword, release.AccountsFile: `["admin","alice"]`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	results, err := b.Set(t.Context(), next)
	if err != nil || len(results) != 5 {
		t.Fatalf("results = %+v, %v", results, err)
	}
	for _, r := range results {
		if !r.Changed || keys.data[r.Key] != next {
			t.Errorf("%s = %+v, key %q", r.App, r, keys.data[r.Key])
		}
		if r.App == appCalibreWeb && (len(r.Others) != 1 || r.Others[0] != "admin") {
			t.Errorf("Calibre-Web's other accounts = %v, want admin", r.Others)
		}
		if got := s.passwords[r.App]; r.App != appDeluge && got != next {
			t.Errorf("%s holds %q", r.App, got)
		}
	}
	if _, left := keys.data[PendingKey]; left || keys.data[release.SharedPasswordKey] != next {
		t.Errorf("the Secret after = %v", keys.data)
	}
}

func TestAnAppWithItsOwnPasswordKeepsIt(t *testing.T) {
	b, keys, s := newBox(t, appEmby, appNavidrome)
	s.passwords[appEmby] = "the-persons-own"
	results, err := b.Set(t.Context(), next)
	if err != nil || results[0].Changed || results[0].Kept == "" || !results[1].Changed {
		t.Fatalf("results = %+v, %v; want Emby kept and Navidrome changed", results, err)
	}
	if keys.data["emby-user-password"] != old || s.passwords[appEmby] != "the-persons-own" {
		t.Error("Emby's password or its key changed")
	}
	if _, left := keys.data[PendingKey]; left {
		t.Error("a finished run left the pending password")
	}
}

func TestAStoppedRunCanBeRunAgain(t *testing.T) {
	for _, app := range []string{appEmby, appNavidrome} {
		t.Run(app, func(t *testing.T) {
			b, keys, s := newBox(t, appEmby, appNavidrome)
			keys.stop = app + "-user-password"
			results, err := b.Set(t.Context(), next)
			if err != nil {
				t.Fatal(err)
			}
			if s.passwords[app] != next || keys.data[keys.stop] != old || keys.data[PendingKey] != next {
				t.Fatalf("the stop didn't land between the app and its key: %+v, %v, %v", results, s.passwords, keys.data)
			}
			keys.stop = ""
			again, err := b.Set(t.Context(), "the-third-one")
			if err != nil || !again[0].Changed || !again[1].Changed {
				t.Fatalf("the second run = %+v, %v", again, err)
			}
			if s.passwords[appEmby] != "the-third-one" || s.passwords[appNavidrome] != "the-third-one" {
				t.Errorf("the apps hold %v", s.passwords)
			}
		})
	}
}

func TestAnAppThatIsDownLosesNothing(t *testing.T) {
	b, keys, s := newBox(t, appEmby, appNavidrome)
	s.down[appEmby] = true
	results, err := b.Set(t.Context(), next)
	if err != nil || results[0].Err == nil || !results[1].Changed {
		t.Fatalf("results = %+v, %v; want Emby failed and Navidrome changed", results, err)
	}
	if _, err := b.Set(t.Context(), "the-third-one"); err == nil {
		t.Fatal("a run replaced the pending password while Emby might have it")
	}
	if keys.data[PendingKey] != next {
		t.Errorf("pending = %q, want %q", keys.data[PendingKey], next)
	}
	s.down[appEmby] = false
	if results, err := b.Set(t.Context(), "the-third-one"); err != nil || !results[0].Changed {
		t.Errorf("results = %+v, %v", results, err)
	}
}

func TestALinkedConfigDirectoryIsRefusedBeforeAnythingChanges(t *testing.T) {
	b, keys, _ := newBox(t, appCalibreWeb)
	linked, other := filepath.Join(b.Config, appCalibreWeb), filepath.Join(b.Config, appDeluge)
	marker := filepath.Join(other, release.PasswordMarker)
	if err := errors.Join(os.Remove(linked), os.Symlink(appDeluge, linked), os.WriteFile(marker, []byte("x"), 0o600)); err != nil {
		t.Fatal(err)
	}
	results, err := b.Set(t.Context(), next)
	if err != nil || results[0].Err == nil {
		t.Fatalf("results = %+v, %v; want Calibre-Web refused", results, err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("box followed the link and removed a file in another app's directory: %v", err)
	}
	if keys.data["calibre-web-user-password"] != old {
		t.Error("a refusal changed Calibre-Web's key")
	}
}

func TestAnAppThatIsOffIsNamed(t *testing.T) {
	b, keys, _ := newBox(t, appNavidrome)
	keys.data["emby-user-password"] = old
	if _, err := b.Set(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	behind, err := b.Behind(t.Context(), next)
	if err != nil || len(behind) != 1 || behind[0].App != appEmby {
		t.Errorf("apps with the old password = %+v, %v; want Emby", behind, err)
	}
	if keys.data["emby-user-password"] != old {
		t.Error("an app that is off got a key its account doesn't have")
	}
}

func TestTheCurrentPasswordRepairsOldKeys(t *testing.T) {
	b, keys, s := newBox(t, appEmby, appNavidrome)
	s.passwords[appEmby], s.passwords[appNavidrome] = next, next
	results, err := b.Set(t.Context(), next)
	if err != nil || !results[0].Changed || !results[1].Changed {
		t.Fatalf("results = %+v, %v", results, err)
	}
	if keys.data["emby-user-password"] != next || keys.data["navidrome-user-password"] != next {
		t.Errorf("the Secret = %v", keys.data)
	}
}

func TestValidPassword(t *testing.T) {
	for password, ok := range map[string]bool{
		"Correct-Horse_9!$%&'": true, `with"quote`: false, `back\slash`: false, "colon:here": false, "two words": false, "naïve": false, "tab\t": false,
	} {
		if err := ValidPassword(password); (err == nil) != ok {
			t.Errorf("ValidPassword(%q) = %v", password, err)
		}
	}
}
