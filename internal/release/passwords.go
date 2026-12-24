package release

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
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

// passwordAccounts is the accounts in one app that box's generated password opens (#577).
func passwordAccounts(root string, uid int, app, login string) []string {
	at, err := safefs.OpenOwned(root, uid)
	if err != nil {
		return []string{login}
	}
	defer at.Close()
	if raw, ok := readSmall(at, path.Join(app, AccountsFile)); ok {
		var names []string
		if json.Unmarshal(raw, &names) == nil {
			for i := range names {
				names[i] = say.Printable(names[i])
			}
			return names
		}
	}
	if raw, ok := readSmall(at, path.Join(app, PasswordMarker)); ok && strings.TrimSpace(string(raw)) == CarriedPassword {
		return nil
	}
	return []string{login}
}

func readSmall(at *safefs.Anchor, name string) ([]byte, bool) {
	f, err := at.Root().OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, 64<<10))
	return raw, err == nil
}

// missingPasswords is each app whose password the chart is about to generate. A failed read
// names none: a stored password must not be printed again (#577).
func (a *Applier) missingPasswords(ctx context.Context, namespace string, values map[string]any) []appPassword {
	if a.OpenSecret == nil {
		return nil
	}
	store, err := a.OpenSecret(namespace)
	if err != nil {
		return nil
	}
	var missing []appPassword
	for _, pw := range appPasswords {
		if !appEnabled(values, pw.app) {
			continue
		}
		if pw.when != "" {
			if on, _ := valueAt(values, pw.when); on != true {
				continue
			}
		}
		if got, err := store.Get(ctx, pw.key); err == nil && got == "" {
			missing = append(missing, pw)
		}
	}
	return missing
}

func (a *Applier) madePasswords(ctx context.Context, namespace string, sb *seedbox.Seedbox, root string, values map[string]any, missing []appPassword) []AppPassword {
	if len(missing) == 0 {
		return nil
	}
	store, err := a.OpenSecret(namespace)
	if err != nil {
		return nil
	}
	login, _ := values["login"].(string)
	uid, _ := sb.Owner()
	var made []AppPassword
	for _, pw := range missing {
		got, err := store.Get(ctx, pw.key)
		if err != nil || got == "" {
			continue
		}
		accounts := passwordAccounts(root, uid, pw.app, login)
		if len(accounts) == 0 {
			a.report().Detail(fmt.Sprintf("the password box made for %s opens none of its accounts", pw.name))
			continue
		}
		made = append(made, AppPassword{App: pw.app, Name: pw.name, Login: strings.Join(accounts, " and "), Password: got})
	}
	return made
}
