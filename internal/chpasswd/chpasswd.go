// Package chpasswd sets a seedbox's app password in every app that takes it
// (`box chpasswd --apps`).
//
// The release Secret's key for an app is the password box believes the app has. An app that
// needs its old password to take a new one (Emby, Navidrome) can only be changed while that
// is true, so its key changes after the app did, and PendingKey holds the new password until
// every app is done. A run that is stopped anywhere can be run again.
package chpasswd

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/apps"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/wait"
)

const (
	PendingKey = "app-password-next"

	appJellyfin   = "jellyfin"
	appEmby       = "emby"
	appNavidrome  = "navidrome"
	appCalibreWeb = "calibre-web"
	appDeluge     = "deluge"

	boxAccount    = "s5n"
	boxAccountKey = "jellyfin-box-password"

	writeTimeout = 30 * time.Second
)

type Secret interface {
	Get(ctx context.Context, key string) (string, error)
	Change(ctx context.Context, set map[string]string, drop ...string) error
}

type Box struct {
	Secret          Secret
	Accounts        []release.AppAccount
	Off             []release.AppAccount
	Login           string
	URL             func(app string) string
	HTTP            apps.Doer
	Restart         func(ctx context.Context, app string) error
	Config          string
	UID             int
	Say             say.Reporter
	VerifyFor, Poll time.Duration
}

type Result struct {
	release.AppAccount
	Login   string
	Changed bool
	Kept    string
	Others  []string
	Err     error
}

var errOwnPassword = errors.New("has its own password")

func Restarts(app string) bool { return app == appCalibreWeb || app == appDeluge }

// ValidPassword refuses what an app's own files can't hold: Jellyfin's first start puts it in
// JSON, and Deluge's auth file splits a line at a colon
// (https://github.com/deluge-torrent/deluge/blob/deluge-2.2.0/deluge/core/authmanager.py).
func ValidPassword(password string) error {
	for _, r := range password {
		if r <= ' ' || r > '~' || strings.ContainsRune(`"\:`, r) {
			return errors.New(`spaces, accented letters, " \ and : aren't allowed`)
		}
	}
	return nil
}

func (b Box) Set(ctx context.Context, password string) ([]Result, error) {
	if err := b.settle(ctx); err != nil {
		return nil, err
	}
	if err := b.Secret.Change(ctx, map[string]string{PendingKey: password}); err != nil {
		return nil, err
	}
	results := make([]Result, 0, len(b.Accounts))
	changed, failed := false, false
	for _, account := range b.Accounts {
		res := b.one(ctx, account, password)
		changed = changed || res.Changed
		failed = failed || res.Err != nil
		results = append(results, res)
	}
	set, drop := map[string]string{}, []string{}
	if changed {
		set[release.SharedPasswordKey] = password
	}
	if !failed {
		drop = append(drop, PendingKey)
	}
	if err := b.write(ctx, set, drop...); err != nil {
		return results, err
	}
	return results, nil
}

func (b Box) Behind(ctx context.Context, password string) ([]release.AppAccount, error) {
	var out []release.AppAccount
	for _, account := range b.Off {
		held, err := b.Secret.Get(ctx, account.Key)
		if err != nil {
			return nil, err
		}
		if held != "" && held != password {
			out = append(out, account)
		}
	}
	return out, nil
}

func (b Box) settle(ctx context.Context) error {
	pending, err := b.Secret.Get(ctx, PendingKey)
	if err != nil || pending == "" {
		return err
	}
	for _, account := range b.Accounts {
		signIn := b.signIn(account.App)
		if signIn == nil {
			continue
		}
		held, err := b.Secret.Get(ctx, account.Key)
		if err != nil {
			return err
		}
		if held == pending {
			continue
		}
		err = signIn(ctx, pending)
		if rejected(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("couldn't check %s after an interrupted run: %w", account.Name, err)
		}
		if err := b.write(ctx, map[string]string{account.Key: pending}); err != nil {
			return err
		}
	}
	return nil
}

func (b Box) signIn(app string) func(ctx context.Context, password string) error {
	switch app {
	case appEmby:
		return func(ctx context.Context, password string) error {
			return apps.NewEmby(b.URL(app), b.HTTP).SignIn(ctx, b.Login, password)
		}
	case appNavidrome:
		return b.navidrome().SignIn
	}
	return nil
}

func (b Box) navidrome() *apps.Navidrome {
	n := apps.NewNavidrome(b.URL(appNavidrome)+"/navidrome", b.Login)
	n.UseHTTP(b.HTTP)
	return n
}

func (b Box) one(ctx context.Context, account release.AppAccount, password string) Result {
	res := Result{AppAccount: account, Login: b.Login}
	label := "changing the password in " + account.Name
	step := say.Or(b.Say, nil).Start(say.Op{Name: account.App, Label: label, Plain: label})
	err := ctx.Err()
	if err == nil {
		err = b.change(ctx, account, password, &res)
	}
	switch {
	case errors.Is(err, errOwnPassword), errors.Is(err, errNoAccount), errors.Is(err, errNoUser):
		res.Kept = err.Error()
		step.Done("password unchanged")
	case err != nil:
		res.Err = err
		step.Failed(err)
	default:
		res.Changed = true
		step.Done("password changed")
	}
	return res
}

var errNoUser = errors.New("no account")

var errNoAccount = errors.New("no account for box")

func (b Box) change(ctx context.Context, account release.AppAccount, password string, res *Result) error {
	switch account.App {
	case appJellyfin:
		if err := b.jellyfin(ctx, password); err != nil {
			return err
		}
	case appEmby, appNavidrome:
		held, err := b.Secret.Get(ctx, account.Key)
		if err != nil {
			return err
		}
		if account.App == appEmby {
			err = apps.NewEmby(b.URL(appEmby), b.HTTP).ChangePassword(ctx, b.Login, held, password)
		} else {
			err = b.navidrome().ChangePassword(ctx, held, password)
		}
		if rejected(err) {
			if err = b.signIn(account.App)(ctx, password); rejected(err) {
				return errOwnPassword
			}
		}
		if err != nil {
			return err
		}
	default:
		return b.restarted(ctx, account, password, res)
	}
	return b.write(ctx, map[string]string{account.Key: password})
}

func (b Box) jellyfin(ctx context.Context, password string) error {
	box, err := b.Secret.Get(ctx, boxAccountKey)
	if err != nil {
		return err
	}
	j := apps.NewJellyfin(b.URL(appJellyfin))
	j.UseHTTP(b.HTTP)
	token, err := j.AuthenticateByName(ctx, boxAccount, box)
	if rejected(err) {
		return errNoAccount
	}
	if err != nil {
		return err
	}
	j.SetToken(token)
	user, found, err := j.FindUser(ctx, b.Login)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w called %s", errNoUser, b.Login)
	}
	return j.SetPassword(ctx, user.ID, password)
}

func (b Box) restarted(ctx context.Context, account release.AppAccount, password string, res *Result) error {
	dir, err := safefs.OpenOwned(filepath.Join(b.Config, account.App), b.UID)
	if err != nil {
		return err
	}
	defer dir.Close()
	had := release.PasswordAccounts(b.Config, b.UID, account.App, b.Login)
	if err := b.write(ctx, map[string]string{account.Key: password}); err != nil {
		return err
	}
	if account.App == appCalibreWeb {
		if err := dir.Root().Remove(release.PasswordMarker); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := b.Restart(ctx, account.App); err != nil {
		return err
	}
	var last error
	waited, err := wait.Until(ctx, b.VerifyFor, b.Poll, func(ctx context.Context) (bool, error) {
		last = b.took(ctx, dir, account.App, password)
		return last == nil, nil
	})
	if err != nil {
		return err
	}
	if !waited.Done {
		return fmt.Errorf("restarted without the new password: %w", last)
	}
	for _, name := range had {
		if !strings.EqualFold(name, b.Login) {
			res.Others = append(res.Others, name)
		}
	}
	return nil
}

func (b Box) took(ctx context.Context, dir *safefs.Anchor, app, password string) error {
	if app == appDeluge {
		return b.delugeTook(dir, password)
	}
	c := apps.NewClient(b.URL(app), b.HTTP)
	c.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(b.Login+":"+password)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/opds", nil)
	if err != nil {
		return err
	}
	req.Header = c.Header
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("signing in answered %d", resp.StatusCode)
	}
	return nil
}

func (b Box) delugeTook(dir *safefs.Anchor, password string) error {
	raw, err := release.ReadSmall(dir, "auth")
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(strings.Split(string(raw), "\n"), func(line string) bool {
		return strings.HasPrefix(line, b.Login+":"+password+":")
	}) {
		return errors.New("old password in its auth file")
	}
	return nil
}

func (b Box) write(ctx context.Context, set map[string]string, drop ...string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	return b.Secret.Change(ctx, set, drop...)
}

func rejected(err error) bool {
	var r *apps.LoginRejectedError
	return errors.As(err, &r)
}
