package setup

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/authelia"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

// The password has three sources and one rule: used once, never written to either
// file, and an empty answer never replaces a working password.

// --password-file is the unattended form: the password reaches the login and
// nothing else.
func TestPasswordFileReachesTheLogin(t *testing.T) {
	h := newHarness(t)
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok"}
	opts.PasswordFile = filepath.Join(h.dir, "password")
	if err := os.WriteFile(opts.PasswordFile, []byte("a passphrase\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if len(h.logins) != 1 {
		t.Fatalf("the login hook ran %d times", len(h.logins))
	}
	login := h.logins[0]
	if login.Password != "a passphrase" || !login.NewPassword {
		t.Fatalf("the login got %q (new %v)", login.Password, login.NewPassword)
	}
	if login.Name != "alice" || login.Host != "box.example.com" {
		t.Fatalf("the login got %+v", login)
	}
	if res.GeneratedPassword != "" {
		t.Fatal("box reported a generated password when one was supplied")
	}
	for _, path := range []string{h.grantPath, h.valuesPath} {
		if h.exists(path) && strings.Contains(h.read(path), "a passphrase") {
			t.Fatalf("%s holds the password", path)
		}
	}
	if strings.Contains(h.out.String(), "a passphrase") {
		t.Fatal("init printed the password")
	}
}

// No answer means box makes one and reports it for the card, writing it nowhere.
func TestGeneratedPasswordIsReportedOnce(t *testing.T) {
	h := newHarness(t)
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok"}

	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if !res.NewPassword || res.GeneratedPassword == "" {
		t.Fatalf("result = %+v", res)
	}
	if len(res.GeneratedPassword) != authelia.GeneratedPasswordLength {
		t.Fatalf("generated password is %d characters", len(res.GeneratedPassword))
	}
	if h.logins[0].Password != res.GeneratedPassword {
		t.Fatal("the login did not get the password box reported")
	}
	for _, path := range []string{h.grantPath, h.valuesPath} {
		if h.exists(path) && strings.Contains(h.read(path), res.GeneratedPassword) {
			t.Fatalf("%s holds the generated password", path)
		}
	}
	if strings.Contains(h.out.String(), res.GeneratedPassword) {
		t.Fatal("init printed the password itself: only the caller's card may")
	}
}

// Enter on a box that already has a password keeps it.
func TestExistingPasswordIsKept(t *testing.T) {
	h := newHarness(t)
	h.decision.HasLogin = func(string) bool { return true }
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok"}

	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if res.NewPassword || res.GeneratedPassword != "" {
		t.Fatalf("result = %+v, want no new password", res)
	}
	if h.logins[0].NewPassword || h.logins[0].Password != "" {
		t.Fatalf("the login got %+v, want to keep what is there", h.logins[0])
	}
}

// `--password-file -` reads stdin, so a pipeline needs no temp file.
func TestPasswordFromStdin(t *testing.T) {
	h := newHarness(t)
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok"}
	opts.PasswordFile = "-"

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("from-a-pipe-please\n"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	saved := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = saved; r.Close() }()

	if _, err := h.run(opts); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if h.logins[0].Password != "from-a-pipe-please" {
		t.Fatalf("the login got %q", h.logins[0].Password)
	}
}

// An empty file and a two-line file are refused by name before anything is
// written: guessing a line is how a box gets a password nobody knows.
func TestPasswordFileRefusesWhatItCannotUse(t *testing.T) {
	for name, content := range map[string]string{
		"empty":     "",
		"two lines": "one\ntwo\n",
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			opts := h.unattended()
			opts.SetTransient = map[string]string{"apps.beta.token": "tok"}
			opts.PasswordFile = filepath.Join(h.dir, "password")
			if err := os.WriteFile(opts.PasswordFile, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := h.run(opts); err == nil {
				t.Fatal("init accepted a password file it cannot read one password from")
			}
			if len(h.logins) != 0 || len(h.applied) != 0 {
				t.Fatal("a refused run reached the hand-over")
			}
		})
	}
}

// A guided answer that breaks a rule is refused with one line and asked again:
// twelve characters, and nothing on the common list. The line never repeats the
// password.
func TestAGuidedPasswordThatBreaksTheRuleIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		answer   string
		wantLine string
	}{
		{"too short", "hunter2", "too short: at least 12 characters"},
		{"too common", "123qweasdzxc", "too common: pick another"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &bytes.Buffer{}
			p := &fakePrompt{secrets: []string{tc.answer, tc.answer, "a long passphrase", "a long passphrase"}}
			d := &Decision{Prompt: p, Say: &say.Plain{W: out}}

			password, newPassword, generated, err := d.askPassword(Options{}, "alice")
			if err != nil {
				t.Fatalf("askPassword: %v", err)
			}
			if password != "a long passphrase" || !newPassword || generated != "" {
				t.Fatalf("the answer became %q (new %v, generated %q)", password, newPassword, generated)
			}
			said := out.String()
			if !strings.Contains(said, tc.wantLine) {
				t.Errorf("the refusal is not %q:\n%s", tc.wantLine, said)
			}
			if strings.Contains(said, tc.answer) {
				t.Errorf("the refusal printed the password:\n%s", said)
			}
		})
	}
}

// The rule itself: twelve runes (not bytes), nothing on the common list whatever
// its case, and no composition rules to satisfy.
func TestThePasswordRule(t *testing.T) {
	for _, tc := range []struct {
		name     string
		password string
		want     string
	}{
		{"eleven characters", "hunter2hunt", "too short: at least 12 characters"},
		{"eleven runes in more bytes", strings.Repeat("é", 11), "too short: at least 12 characters"},
		{"twelve runes in more bytes", strings.Repeat("é", 12), ""},
		{"the commonest password is short first", "password", "too short: at least 12 characters"},
		{"a common password", "123qweasdzxc", "too common: pick another"},
		{"a common password in caps", "123QWEASDZXC", "too common: pick another"},
		{"empty", "", "too short: at least 12 characters"},
		{"a passphrase", "correct horse battery staple", ""},
		{"no capital and no digit", "twelveletters", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePassword(tc.password)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("a password that breaks no rule was refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("%q was accepted", tc.password)
			}
			if err.Error() != tc.want {
				t.Errorf("refusal = %q, want %q", err, tc.want)
			}
		})
	}
}

// The password box makes is long enough by construction: the rule never refuses
// what box itself generates.
func TestAGeneratedPasswordPassesTheRule(t *testing.T) {
	for i := 0; i < 20; i++ {
		password, err := authelia.GeneratePassword()
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidatePassword(password); err != nil {
			t.Fatalf("box's own password was refused: %v", err)
		}
	}
}

// Unattended, the file is refused rather than guessed at differently: a password
// that breaks a rule stops the run before it writes anything.
func TestPasswordFileRefusesOneThatBreaksTheRule(t *testing.T) {
	for name, tc := range map[string]struct {
		password string
		want     string
	}{
		"too short":  {"hunter2", "too short: at least 12 characters"},
		"too common": {"123qweasdzxc", "too common: pick another"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			opts := h.unattended()
			opts.SetTransient = map[string]string{"apps.beta.token": "tok"}
			opts.PasswordFile = filepath.Join(h.dir, "password")
			if err := os.WriteFile(opts.PasswordFile, []byte(tc.password+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := h.run(opts)
			if err == nil {
				t.Fatalf("%q was accepted", tc.password)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the refusal is %v, want it to name %q", err, tc.want)
			}
			if strings.Contains(err.Error(), tc.password) {
				t.Fatal("the refusal printed the password")
			}
			if len(h.logins) != 0 || len(h.applied) != 0 {
				t.Fatal("a refused password reached the hand-over")
			}
			if h.exists(h.grantPath) || h.exists(h.valuesPath) {
				t.Fatal("a refused password wrote a file")
			}
		})
	}
}

// The rules are generated from this document, so init's app list must be in it.
func TestLoginCarriesTheEnabledApps(t *testing.T) {
	h := newHarness(t)
	opts := h.unattended()
	opts.SetTransient = map[string]string{"apps.beta.token": "tok"}
	opts.Apps = []string{"alpha", "beta"}
	if _, err := h.run(opts); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	var names []string
	for _, inst := range seedbox.Instances(h.logins[0].Values) {
		names = append(names, inst.Name)
	}
	if strings.Join(names, ",") != "alpha,beta" {
		t.Fatalf("instances = %v, want the apps the operator kept", names)
	}
}

// The login questions come before the files are written, like every other one.
func TestCancelledAtThePasswordWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha"}}
	h.prompt.cancelAt = "secret"

	if _, err := h.run(h.options()); err == nil {
		t.Fatal("a cancelled password question did not stop init")
	}
	if h.exists(h.grantPath) || h.exists(h.valuesPath) {
		t.Fatal("a cancelled run wrote a file")
	}
	if len(h.applied) != 0 {
		t.Fatal("a cancelled run reached the hand-over")
	}
	if !strings.Contains(h.out.String(), "oh heck, nvm") {
		t.Fatalf("init did not say it stopped:\n%s", h.out)
	}
}
