package setup

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/swizzin/s5n/internal/authelia"
	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/setup/commonpw"
)

// The login's two questions: the name is a grant answer offered back on a re-run, the
// password used once and hashed, never written to a file, a log or either document.

// SeedboxNamespace is s5n-<login>, beside box's own s5n-system and s5n-gateway
// (docs/box.md, "Scopes: root and users"). Root's seedbox is not special.
func SeedboxNamespace(login string) string { return "s5n-" + login }

// NamespaceFor is SeedboxNamespace, refused when the login cannot make one: box's own
// namespaces are not a seedbox's, and the result must be a DNS-1123 label. Only a
// first run with no --namespace derives one; a re-run keeps the grant's.
func NamespaceFor(login string) (string, error) {
	ns := SeedboxNamespace(login)
	switch ns {
	case "s5n-system", "s5n-gateway":
		return "", fmt.Errorf("login %q: a seedbox's namespace is s5n-<login>, and %s is box's own", login, ns)
	}
	if err := validNamespace(ns); err != nil {
		return "", fmt.Errorf("login %q: a seedbox's namespace is s5n-<login>, and %q is not one: %w", login, ns, err)
	}
	return ns, nil
}

// ValidateLogin is Authelia's login shape plus a namespace box can create. Where the
// namespace comes from elsewhere (the grant, or --namespace), only the shape applies;
// see askLogin.
func ValidateLogin(login string) error {
	if err := authelia.ValidateLogin(login); err != nil {
		return err
	}
	_, err := NamespaceFor(login)
	return err
}

// askLogin resolves the one account: the flag, the grant, the OS account that owns
// the box's files (puid), then whoever ran the command. The login and the file owner
// are different things, so the default follows the files and the operator can say
// otherwise.
func (d *Decision) askLogin(opts Options, base, grantNow map[string]any, puid int, derives bool) (string, error) {
	// The login names the namespace only when this run derives one; otherwise it is
	// only Authelia's account.
	validate := authelia.ValidateLogin
	if derives {
		validate = ValidateLogin
	}
	def := strings.TrimSpace(text(prefill(base, grantNow, "login")))
	if given := strings.TrimSpace(opts.Login); given != "" {
		def = given
	}
	if def == "" && d.UserLookup != nil {
		if name, ok := d.UserLookup(puid); ok {
			def = strings.TrimSpace(name)
		}
	}
	if def == "" {
		def = strings.TrimSpace(opts.DefaultLogin)
	}
	// A flow running init on a host with no box holds this answer already: it is a
	// decision, not a starting answer, so the question is not asked again.
	if opts.Adopting && strings.TrimSpace(opts.Login) != "" {
		given := strings.TrimSpace(opts.Login)
		if err := validate(given); err != nil {
			return "", fmt.Errorf("--login %q: %w", given, err)
		}
		return given, nil
	}
	if opts.Unattended {
		if def == "" {
			return "", errors.New("--login is needed: the account the login page admits")
		}
		if err := validate(def); err != nil {
			return "", fmt.Errorf("--login %q: %w", def, err)
		}
		return def, nil
	}
	return d.Prompt.Input(Input{
		Key:      "login",
		Prompt:   "login name",
		Help:     "the account the login page admits",
		Default:  def,
		Validate: validate,
		Record:   "web login",
	})
}

// ValidatePassword is the rule for a login password NIST 800-63B states: at least
// twelve runes, nothing on the common list, and no composition rules beyond that.
// It runs only where a password is set: a stored one is a hash and is never
// re-checked.
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < minPasswordRunes {
		return fmt.Errorf("too short: at least %d characters", minPasswordRunes)
	}
	if commonpw.Is(password) {
		return errors.New("too common: pick another")
	}
	return nil
}

// minPasswordRunes is the length box asks for: twelve characters, counted as runes
// so a password in another script is not worth less.
const minPasswordRunes = 12

// askPassword is the password for one run: --password-file, asked twice, or generated.
// An empty answer on a box with a row keeps it, so a re-run does not log everyone out;
// with none, box makes one and returns it to print once.
func (d *Decision) askPassword(opts Options, login string) (password string, newPassword bool, generated string, err error) {
	if opts.PasswordFile != "" {
		password, err := readPasswordFile(opts.PasswordFile)
		if err != nil {
			return "", false, "", err
		}
		if err := ValidatePassword(password); err != nil {
			return "", false, "", fmt.Errorf("--password-file: %w", err)
		}
		return password, true, "", nil
	}

	have := false
	if d.HasLogin != nil {
		have = d.HasLogin(login)
	}
	if opts.Unattended {
		if have {
			return "", false, "", nil
		}
		password, err := authelia.GeneratePassword()
		if err != nil {
			return "", false, "", err
		}
		return password, true, password, nil
	}

	help, empty := emptyMakesOne, "box makes one"
	if have {
		help, empty = "empty: keep the current one", "kept"
	}
	typed, _, err := typePassword(d.Prompt, d.report(), "password", help, empty, ValidatePassword)
	if err != nil {
		return "", false, "", err
	}
	if typed != "" {
		return typed, true, "", nil
	}
	if have {
		return "", false, "", nil
	}
	password, err = authelia.GeneratePassword()
	if err != nil {
		return "", false, "", err
	}
	return password, true, password, nil
}

const emptyMakesOne = "empty: box makes one"

func typePassword(prompt Prompter, out say.Reporter, name, help, empty string, valid func(string) error) (password string, settled bool, err error) {
	for attempt := 0; attempt < 3; attempt++ {
		first, err := prompt.Secret(Secret{Key: "login.password", Prompt: name, Help: help, Optional: true, Empty: empty})
		if err != nil {
			return "", false, err
		}
		if first == "" {
			return "", true, nil
		}
		again, err := prompt.Secret(Secret{Key: "login.password", Prompt: name + " again", Optional: true})
		if err != nil {
			return "", false, err
		}
		if first != again {
			out.Line("the two passwords do not match; try again")
			continue
		}
		if err := valid(first); err != nil {
			out.Line(err.Error())
			continue
		}
		return first, true, nil
	}
	return "", false, nil
}

// NewPassword is where `box chpasswd` gets a password (#275).
type NewPassword struct {
	Name       string
	File       string
	Unattended bool
	Valid      func(string) error
	Prompt     Prompter
	Say        say.Reporter
}

func (n NewPassword) Get() (password string, made bool, err error) {
	if n.File != "" {
		password, err := readPasswordFile(n.File)
		if err != nil {
			return "", false, err
		}
		if err := n.Valid(password); err != nil {
			return "", false, fmt.Errorf("--password-file: %w", err)
		}
		return password, false, nil
	}
	if !n.Unattended {
		typed, settled, err := typePassword(n.Prompt, say.Or(n.Say, nil), n.Name, emptyMakesOne, "box makes one", n.Valid)
		if err != nil {
			return "", false, err
		}
		if !settled {
			return "", false, errors.New("no password was set")
		}
		if typed != "" {
			return typed, false, nil
		}
	}
	password, err = authelia.GeneratePassword()
	return password, true, err
}

// readPasswordFile reads one password from a file, or stdin for "-". A file with more
// than one line is refused rather than guessed at, and the value never appears in an
// error.
func readPasswordFile(path string) (string, error) {
	var (
		raw []byte
		err error
	)
	if path == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return "", fmt.Errorf("read the password: %w", err)
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
	if strings.TrimSpace(value) == "" {
		return "", errors.New("--password-file is empty: give it one password, or leave the flag off and box makes one")
	}
	if strings.ContainsAny(value, "\r\n") {
		return "", errors.New("--password-file holds more than one line: give it one password")
	}
	return value, nil
}

// withApps is the values document with init's app list applied: the enabled flag for
// every app the catalog knows. The login's rule generation reads it, and it needs no
// schema check: the instances it walks are grant keys a values file cannot set.
func withApps(base map[string]any, apps []string, cat *catalog.Catalog) map[string]any {
	entries, _ := base["apps"].(map[string]any)
	for _, name := range cat.Names() {
		entry, ok := entries[name].(map[string]any)
		if !ok {
			continue
		}
		entry["enabled"] = contains(apps, name)
	}
	return base
}
