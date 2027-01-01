package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

const (
	// PasswordMarker is in an app's config directory. The chart's Calibre-Web init writes the
	// hash it made there; a migration writes CarriedPassword (#575).
	PasswordMarker = ".s5n-user-password"
	// CarriedPassword says the login's account came with its own password (#577).
	CarriedPassword = "carried"
	// AccountsFile is the accounts box's password opens, checked by the chart's Calibre-Web init
	// on every start (#577).
	AccountsFile = ".s5n-password-accounts"
	// ResetPassword is no hash, so it opens nothing until the chart's init replaces it (#575).
	ResetPassword = "s5n:reset"
)

// ResetsPasswords says this chart's init replaces ResetPassword: a migration onto an installed
// box keeps the chart that box has (#575).
func (c Chart) ResetsPasswords() bool {
	if c.loaded == nil {
		return false
	}
	for _, f := range c.loaded.Templates {
		if bytes.Contains(f.Data, []byte(ResetPassword)) {
			return true
		}
	}
	return false
}

// PasswordAccounts is the accounts in one app that box's generated password opens (#577).
func PasswordAccounts(root string, uid int, app, login string) []string {
	at, err := safefs.OpenOwned(root, uid)
	if err != nil {
		return []string{login}
	}
	defer at.Close()
	if raw, err := ReadSmall(at, path.Join(app, AccountsFile)); err == nil {
		var names []string
		if json.Unmarshal(raw, &names) == nil {
			for i := range names {
				names[i] = say.Printable(names[i])
			}
			return names
		}
	}
	if raw, err := ReadSmall(at, path.Join(app, PasswordMarker)); err == nil && strings.TrimSpace(string(raw)) == CarriedPassword {
		return nil
	}
	return []string{login}
}

func ReadSmall(at *safefs.Anchor, name string) ([]byte, error) {
	f, err := at.Root().OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", name)
	}
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

// SharedPasswordKey is the password every app account box makes starts with (#275).
const SharedPasswordKey = "app-password"

// passwordsBefore is what the Secret held before the release.
type passwordsBefore struct {
	// missing is each app whose password the chart is about to write.
	missing []appPassword
	known   string
}

// missingPasswords reads the Secret before the release. A failed read names no app: a
// stored password must not be printed again (#577).
func (a *Applier) missingPasswords(ctx context.Context, namespace string, sb *seedbox.Seedbox, root string, deployed, values map[string]any) passwordsBefore {
	var before passwordsBefore
	if a.OpenSecret == nil || !slices.ContainsFunc(appPasswords, func(pw appPassword) bool { return pw.on(values) }) {
		return before
	}
	store, err := a.OpenSecret(namespace)
	if err != nil {
		return before
	}
	shared, err := store.Get(ctx, SharedPasswordKey)
	if err != nil {
		return before
	}
	login, _ := values["login"].(string)
	uid, _ := sb.Owner()
	for _, pw := range appPasswords {
		got, err := store.Get(ctx, pw.key)
		if err != nil {
			continue
		}
		if got != "" && pw.on(values) && !pw.on(deployed) && neverRan(root, uid, pw.app) {
			if err := store.Change(ctx, nil, pw.key); err != nil {
				a.report().Detail(fmt.Sprintf("drop %s's old password: %v", pw.name, err))
				continue
			}
			got = ""
		}
		if got != "" && got == shared && len(PasswordAccounts(root, uid, pw.app, login)) > 0 {
			before.known = shared
		}
		if got == "" && pw.on(values) {
			before.missing = append(before.missing, pw)
		}
	}
	return before
}

// neverRan says an app has no account yet: its config is gone or empty, as
// `box remove --purge` leaves it (#275).
func neverRan(root string, uid int, app string) bool {
	at, err := safefs.OpenOwned(root, uid)
	if err != nil {
		return false
	}
	defer at.Close()
	dir, err := at.Root().Open(app)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	defer dir.Close()
	_, err = dir.ReadDir(1)
	return errors.Is(err, io.EOF)
}

// AppAccount is one app with an account box gives a password (#275).
type AppAccount struct {
	App, Name, Key string
}

func AppAccounts(values map[string]any) (on, off []AppAccount) {
	for _, pw := range appPasswords {
		account := AppAccount{App: pw.app, Name: pw.name, Key: pw.key}
		if pw.on(values) {
			on = append(on, account)
		} else {
			off = append(off, account)
		}
	}
	return on, off
}

func (pw appPassword) on(values map[string]any) bool {
	if !appEnabled(values, pw.app) {
		return false
	}
	if pw.when == "" {
		return true
	}
	on, _ := valueAt(values, pw.when)
	return on == true
}

func (a *Applier) madePasswords(ctx context.Context, namespace string, sb *seedbox.Seedbox, root string, values map[string]any, before passwordsBefore) []AppPassword {
	if len(before.missing) == 0 {
		return nil
	}
	store, err := a.OpenSecret(namespace)
	if err != nil {
		return nil
	}
	shared, err := store.Get(ctx, SharedPasswordKey)
	if err != nil {
		return nil
	}
	login, _ := values["login"].(string)
	uid, _ := sb.Owner()
	var made []AppPassword
	for _, pw := range before.missing {
		got, err := store.Get(ctx, pw.key)
		if err != nil || got == "" {
			continue
		}
		accounts := PasswordAccounts(root, uid, pw.app, login)
		if len(accounts) == 0 {
			a.report().Detail(fmt.Sprintf("the password box made for %s opens none of its accounts", pw.name))
			continue
		}
		made = append(made, AppPassword{
			App: pw.app, Name: pw.name, Login: strings.Join(accounts, " and "), Password: got,
			Shared: got == shared, Known: got == before.known,
		})
	}
	return made
}
