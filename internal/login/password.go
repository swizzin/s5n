package login

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/swizzin/s5n/internal/authelia"
)

func putPassword(db *authelia.Users, name, password string) error {
	digest, err := authelia.HashPassword(password)
	if err != nil {
		return err
	}
	row, _ := db.Get(name)
	db.Put(authelia.User{Login: name, DisplayName: name, Password: digest, Groups: row.Groups})
	return nil
}

// SetPassword replaces one login's password. Authelia reloads the file by itself
// (internal/service/file_watcher.go:150-180 at v4.39.28).
func SetPassword(host Host, dir, name, password string) error {
	path := filepath.Join(dir, authelia.UsersDBFile)
	raw, err := host.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: no login yet", ErrNoRow)
	}
	if err != nil {
		return err
	}
	db, err := authelia.ParseUsers(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if _, ok := db.Get(name); !ok {
		return fmt.Errorf("%w: no login called %s", ErrNoRow, name)
	}
	if err := putPassword(db, name, password); err != nil {
		return err
	}
	return host.WriteFile(path, db.Render(), 0o600)
}
