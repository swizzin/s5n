package calibreweb

import (
	"context"
	"crypto/pbkdf2"
	"crypto/sha1" //nolint:gosec // an old Werkzeug hash names it
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/scrypt"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

const (
	userTable = "user"
	// adminName and defaultPassword are the account a new app.db has
	// (cps/ub.py:679-685 and cps/constants.py:140 at 0.6.28).
	adminName       = "admin"
	defaultPassword = "admin123"
	// roleAnonymous is the guest row's bit (cps/constants.py:67 at 0.6.28).
	roleAnonymous = 1 << 5
	// roleAdmin can set any password, its own included (cps/constants.py:62 and
	// cps/web.py:1561 at 0.6.28).
	roleAdmin = 1 << 0
)

type account struct {
	id             int64
	name, password string
	guest, admin   bool
}

func (a account) hasDefault() bool {
	return a.password == release.ResetPassword || isPassword(a.password, defaultPassword)
}

// accounts decides which account the box login gets and which passwords stay. The notes never
// name the login: the summary is agreed to before the install asks for one (#575).
func accounts(ctx context.Context, db *sql.DB, in rewrite.Input, rep *rewrite.Report) ([]edit, error) {
	all, err := readAccounts(ctx, db)
	if err != nil {
		return nil, err
	}
	users := slices.DeleteFunc(slices.Clone(all), func(a account) bool { return a.guest })
	if len(users) == 0 {
		return nil, nil
	}
	taken := slices.ContainsFunc(all, func(a account) bool { return strings.EqualFold(a.name, in.Login) })
	var edits []edit
	mine, admin := -1, -1
	for i, u := range users {
		if in.Login != "" && strings.EqualFold(u.name, in.Login) {
			mine = i
		}
		if strings.EqualFold(u.name, adminName) {
			admin = i
		}
	}
	if mine < 0 && admin >= 0 && in.Login != "" && !taken {
		mine = admin
		edits = append(edits, edit{table: userTable, column: "name", id: users[admin].id, value: text(in.Login)})
	}
	var reset []string
	for _, u := range users {
		if !u.hasDefault() {
			continue
		}
		reset = append(reset, say.Printable(u.name))
		if in.ResetsPasswords && u.password != release.ResetPassword {
			edits = append(edits, edit{table: userTable, column: "password", id: u.id, value: text(release.ResetPassword)})
		}
	}
	rep.KeepsPassword = mine >= 0 && users[mine].password != "" && !users[mine].hasDefault()

	switch {
	case admin >= 0 && len(users) == 1:
		rep.Notes = append(rep.Notes, "its admin account will be renamed to your box login")
		rep.SignIn = append(rep.SignIn, "admin will be renamed to your box login")
	case admin >= 0:
		rep.Notes = append(rep.Notes, "if none of its accounts has your box login's name, admin will be renamed to it")
		rep.SignIn = append(rep.SignIn, "admin will be renamed to your box login, unless another account already has that name")
	}
	if len(reset) < len(users) {
		rep.Notes = append(rep.Notes, "its accounts will keep their passwords")
	}
	if len(reset) > 0 {
		next := "box will set a new one and print it after the move"
		switch {
		case !in.ResetsPasswords:
			next = "change it after the move"
		case len(users) == 1 && users[0].admin:
			next += ". If you miss it, open Calibre-Web in your browser and set your own on your account page"
		}
		if in.ResetsPasswords {
			rep.SignIn = append(rep.SignIn, fmt.Sprintf("box will replace the default password of %s and print the new one at the end", strings.Join(reset, " and ")))
		}
		rep.Notes = append(rep.Notes, fmt.Sprintf("the password of %s is still Calibre-Web's default. %s", strings.Join(reset, " and "), next))
	}
	rep.Notes = append(rep.Notes, "in e-readers, change the address to "+in.Targets[in.App].URLBase+"/opds. If admin was renamed, sign in with the new name")
	return edits, nil
}

func text(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

func readAccounts(ctx context.Context, db *sql.DB) ([]account, error) {
	columns, err := sqlitedb.Columns(ctx, db, userTable)
	if err != nil {
		return nil, fmt.Errorf("calibre-web: read %s: %w", userTable, err)
	}
	if len(columns) == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, name, password, coalesce(role, 0) & ? <> 0, coalesce(role, 0) & ? <> 0 FROM "user" ORDER BY id`, roleAnonymous, roleAdmin)
	if err != nil {
		return nil, fmt.Errorf("calibre-web: read %s: %w", userTable, err)
	}
	defer rows.Close()
	var out []account
	for rows.Next() {
		var a account
		var name, password sql.NullString
		if err := rows.Scan(&a.id, &name, &password, &a.guest, &a.admin); err != nil {
			return nil, fmt.Errorf("calibre-web: read %s: %w", userTable, err)
		}
		a.name, a.password = name.String, password.String
		out = append(out, a)
	}
	return out, rows.Err()
}

// isPassword checks a hash as Werkzeug writes it, method$salt$hex
// (https://github.com/pallets/werkzeug/blob/3.1.3/src/werkzeug/security.py).
func isPassword(stored, password string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) != 3 {
		return false
	}
	want, err := hex.DecodeString(parts[2])
	if err != nil || len(want) == 0 || len(want) > 64 {
		return false
	}
	method, salt := strings.Split(parts[0], ":"), []byte(parts[1])
	var got []byte
	switch {
	case method[0] == "scrypt" && len(method) == 4:
		n, r, p := number(method[1], 1<<17), number(method[2], 16), number(method[3], 4)
		got, err = scrypt.Key([]byte(password), salt, n, r, p, len(want))
	case method[0] == "pbkdf2" && len(method) == 3:
		rounds := number(method[2], 5_000_000)
		if rounds == 0 {
			return false
		}
		switch method[1] {
		case "sha1":
			got, err = pbkdf2.Key(sha1.New, password, salt, rounds, len(want))
		case "sha256":
			got, err = pbkdf2.Key(sha256.New, password, salt, rounds, len(want))
		case "sha512":
			got, err = pbkdf2.Key(sha512.New, password, salt, rounds, len(want))
		}
	}
	return err == nil && len(got) > 0 && subtle.ConstantTimeCompare(got, want) == 1
}

// number is zero for a cost no Werkzeug default reaches, which scrypt.Key refuses
// (https://pkg.go.dev/golang.org/x/crypto/scrypt#Key).
func number(s string, limit int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > limit {
		return 0
	}
	return n
}
