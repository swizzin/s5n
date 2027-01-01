package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/authelia"
	"github.com/swizzin/s5n/internal/chpasswd"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

type loginFiles map[string][]byte

func (f loginFiles) EnsureDir(string, fs.FileMode, int, int) (bool, error) { return false, nil }

func (f loginFiles) ReadFile(path string) ([]byte, error) {
	if raw, ok := f[path]; ok {
		return raw, nil
	}
	return nil, fs.ErrNotExist
}

func (f loginFiles) WriteFile(path string, data []byte, _ fs.FileMode) error {
	f[path] = data
	return nil
}

func TestChpasswdPrintsOnlyAPasswordBoxMade(t *testing.T) {
	path := filepath.Join("/state", authelia.UsersDBFile)
	digest, err := authelia.HashPassword("the old password")
	if err != nil {
		t.Fatal(err)
	}
	db := authelia.NewUsers()
	db.Put(authelia.User{Login: "alice", DisplayName: "alice", Password: digest})
	for _, made := range []bool{true, false} {
		files := loginFiles{path: db.Render()}
		var screen bytes.Buffer
		c := loginChange{host: files, dir: "/state", name: "alice", out: &say.Plain{W: &screen}}
		c.signOut = func(context.Context) error {
			if bytes.Equal(files[path], db.Render()) {
				t.Error("browsers were signed out before the password changed")
			}
			return errors.New("no cluster")
		}
		err := c.run(t.Context(), "a-password-nobody-has", made)
		if err == nil || !strings.Contains(err.Error(), "password changed") {
			t.Errorf("a failed sign-out = %v, want an error that says the password changed", err)
		}
		if strings.Contains(screen.String(), "a-password-nobody-has") != made {
			t.Errorf("made %v, printed %q", made, screen.String())
		}
	}
}

func TestTheAppPasswordReportNamesWhatChanged(t *testing.T) {
	var screen bytes.Buffer
	c := appsChange{out: &say.Plain{W: &screen}}
	account := func(app, name string) release.AppAccount { return release.AppAccount{App: app, Name: name} }
	c.report([]chpasswd.Result{
		{AppAccount: account("jellyfin", "Jellyfin"), Login: "alice", Changed: true},
		{AppAccount: account("calibre-web", "Calibre-Web"), Login: "alice", Changed: true, Others: []string{"admin"}},
		{AppAccount: account("emby", "Emby"), Login: "alice", Kept: "has its own password"},
		{AppAccount: account("navidrome", "Navidrome"), Login: "alice", Err: errors.New("down")},
	}, "the-new-app-password", true)
	got := screen.String()
	t.Log(got)
	for _, want := range []string{
		"app password: the-new-app-password  (shown once, for Jellyfin and Calibre-Web as alice)",
		"change it in Emby", "password unchanged for admin",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Navidrome") {
		t.Errorf("an app that failed is listed as changed:\n%s", got)
	}
}
