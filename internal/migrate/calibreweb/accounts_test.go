package calibreweb

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/release"
)

// Written by generate_password_hash
// (https://github.com/pallets/werkzeug/blob/3.1.3/src/werkzeug/security.py).
const (
	defaultScrypt = "scrypt:32768:8:1$WraGXPVk3pZ6j3Hk$03ffce315c6e7a731673b580f7581f707bf4f6a3bebcaec408adca692d50d91e9f139572fdcd6b3fd1856edd3dbfb1a75680ebde426d3345be50a2a3ec237ae4"
	otherScrypt   = "scrypt:32768:8:1$MIK3VR31HsXgvQPX$800d3dfd72f811e40aee210cc0122d8870005f352543953c770e95338790f782195f7685dfa69856e3fe27e1153a78a2226b51b9f2d16031d01f09afa4364bb9"
	defaultSHA256 = "pbkdf2:sha256:1000$gMPy5IghXimPCh7b$cd3e4216f203f038e57cb2acc16b90d420af8512187a2c6a6b0309693b68a39e"
	defaultSHA1   = "pbkdf2:sha1:1000$yzRhnOfMkrmei17p$fa3887db1d0793b7ac9851238c346fe0ae3109a6"
)

func TestTheDefaultPasswordIsKnownByItsHash(t *testing.T) {
	for stored, want := range map[string]bool{
		defaultScrypt: true, defaultSHA256: true, defaultSHA1: true,
		otherScrypt: false, "": false, "hash-of-her-password": false, "scrypt:3$a$b": false,
		"scrypt:1073741824:8:1$a$00": false, "pbkdf2:md4:1$a$00": false, "pbkdf2:sha256:0$a$00": false,
		"pbkdf2:sha256:1000$gMPy5IghXimPCh7b$": false,
	} {
		if got := isPassword(stored, defaultPassword); got != want {
			t.Errorf("isPassword(%q) = %v, want %v", stored, got, want)
		}
	}
}

func TestAMigratedAccountKeepsItsPassword(t *testing.T) {
	const guest = "('Guest', 'g', 32, '')"
	for _, c := range []struct {
		name, login, users string
		want               []string
		keeps              bool
		oldChart           bool
		notes              []string
	}{
		{name: "stock swizzin", login: "alice", users: "('admin', 'a', 479, 'hers'), " + guest,
			want: []string{"alice hers", "Guest "}, keeps: true,
			notes: []string{"its admin account will be renamed to your box login", "will keep their passwords", "/calibre-web/opds"}},
		{name: "her own account beside admin", login: "alice", users: "('admin', 'a', 479, 'theirs'), ('Alice', 'b', 2, 'hers')",
			want: []string{"admin theirs", "Alice hers"}, keeps: true,
			notes: []string{"if none of its accounts has your box login's name"}},
		{name: "admin still on the default beside hers", login: "alice", users: "('admin', 'a', 479, '" + defaultScrypt + "'), ('alice', 'b', 2, 'hers')",
			want: []string{"admin " + release.ResetPassword, "alice hers"}, keeps: true,
			notes: []string{"the password of admin is still Calibre-Web's default"}},
		{name: "stock swizzin on the default", login: "alice", users: "('admin', 'a', 479, '" + defaultScrypt + "')",
			want:  []string{"alice " + release.ResetPassword},
			notes: []string{"the password of admin is still Calibre-Web's default"}},
		{name: "an installed box whose chart can't reset one", oldChart: true, login: "alice", users: "('admin', 'a', 479, '" + defaultScrypt + "'), ('alice', 'b', 2, 'hers')",
			want: []string{"admin " + defaultScrypt, "alice hers"}, keeps: true,
			notes: []string{"the password of admin is still Calibre-Web's default. change it after the move"}},
		{name: "a name a terminal would act on", login: "alice", users: "('b' || char(27) || '[2Job', 'a', 1, '" + defaultScrypt + "'), ('alice', 'b', 2, 'hers')",
			want: []string{"b\x1b[2Job " + release.ResetPassword, "alice hers"}, keeps: true,
			notes: []string{"the password of b[2Job is still"}},
		{name: "an account with no password", login: "alice", users: "('admin', 'a', 479, '')",
			want: []string{"alice "}},
		{name: "a login called guest", login: "guest", users: "('admin', 'a', 479, 'hers'), " + guest,
			want: []string{"admin hers", "Guest "}},
		{name: "nobody box can name", login: "alice", users: "('bob', 'a', 1, 'his')",
			want: []string{"bob his"}},
		{name: "a login called admin", login: "admin", users: "('admin', 'a', 479, 'hers')",
			want: []string{"admin hers"}, keeps: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cut := strings.Index(fixture, "INSERT INTO user")
			in := setup(t, fixture[:cut]+"INSERT INTO user (name, email, role, password) VALUES "+c.users+";")
			in.Targets = map[string]rewrite.Endpoint{"calibre-web": {URLBase: "/calibre-web"}}
			in.ResetsPasswords = !c.oldChart
			before, err := rewriter.Check(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			in.Login = c.login
			check, err := rewriter.Check(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			// The person agrees to the summary before the install asks for the login (#575).
			if !slices.Equal(before.Notes, check.Notes) || !slices.Equal(before.Changes, check.Changes) || !slices.Equal(before.SignIn, check.SignIn) {
				t.Errorf("the login changes the summary:\n%v\n%v", before, check)
			}
			rep, err := rewriter.Write(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if rep.KeepsPassword != c.keeps || check.KeepsPassword != c.keeps {
				t.Errorf("keeps %v, want %v", rep.KeepsPassword, c.keeps)
			}
			if got := storedAccounts(t, in); !slices.Equal(got, c.want) {
				t.Errorf("accounts = %q, want %q", got, c.want)
			}
			for _, want := range c.notes {
				if !strings.Contains(strings.Join(rep.Notes, "\n"), want) {
					t.Errorf("the notes don't say %q: %q", want, rep.Notes)
				}
			}
		})
	}
}

// The note is agreed to before box knows the login, so it says how to set a missed password only
// when that works for any login (#575).
func TestTheNoteSaysHowToSetAMissedPassword(t *testing.T) {
	const admin = "('admin', 'a', 479, '" + defaultScrypt + "')"
	for _, c := range []struct {
		name, users string
		oldChart    bool
		want        bool
	}{
		{name: "stock swizzin", users: admin, want: true},
		{name: "a chart that can't reset one", users: admin, oldChart: true},
		{name: "a login that may not be the administrator", users: admin + ", ('alice', 'b', 2, 'hers')"},
		{name: "an account that is not an administrator", users: "('bob', 'a', 2, '" + defaultScrypt + "')"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cut := strings.Index(fixture, "INSERT INTO user")
			in := setup(t, fixture[:cut]+"INSERT INTO user (name, email, role, password) VALUES "+c.users+";")
			in.ResetsPasswords = !c.oldChart
			rep, err := rewriter.Check(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(strings.Join(rep.Notes, "\n"), "set your own on your account page"); got != c.want {
				t.Errorf("the notes say how: %v, want %v: %q", got, c.want, rep.Notes)
			}
		})
	}
}

func TestThePlanSaysHowSigningInWillChange(t *testing.T) {
	const (
		stock   = "('admin', 'a', 479, '" + defaultScrypt + "')"
		renamed = "admin will be renamed to your box login"
		maybe   = "admin will be renamed to your box login, unless another account already has that name"
	)
	for _, c := range []struct {
		name, users string
		oldChart    bool
		want        []string
	}{
		{name: "stock swizzin", users: stock,
			want: []string{renamed, "box will replace the default password of admin and print the new one at the end"}},
		{name: "a password of their own", users: "('admin', 'a', 479, 'theirs')", want: []string{renamed}},
		{name: "a chart that can't reset one", users: stock, oldChart: true, want: []string{renamed}},
		{name: "two on the default", users: stock + ", ('bob', 'b', 2, '" + defaultScrypt + "')",
			want: []string{maybe, "box will replace the default password of admin and bob and print the new one at the end"}},
		{name: "no admin", users: "('bob', 'b', 1, 'theirs')"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cut := strings.Index(fixture, "INSERT INTO user")
			in := setup(t, fixture[:cut]+"INSERT INTO user (name, email, role, password) VALUES "+c.users+";")
			in.ResetsPasswords = !c.oldChart
			rep, err := rewriter.Check(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rep.SignIn, c.want) {
				t.Errorf("the plan says %q, want %q", rep.SignIn, c.want)
			}
		})
	}
}

func storedAccounts(t *testing.T, in rewrite.Input) []string {
	t.Helper()
	db, err := sql.Open("sqlite", in.Dir+"/"+dbName)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(context.Background(), `SELECT name || ' ' || password FROM user ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}
