package wiring

import "testing"

// An app that keeps no accounts of its own signs in through one receipt row, and that
// row is the fix a person follows.
func TestSignInPending(t *testing.T) {
	const detail = `neither the box's account "s5n" nor "alice" signs in: set "s5n"'s password to the release Secret's jellyfin-box-password, then apply again`
	for _, c := range []struct {
		name    string
		app     string
		steps   []Step
		step    string
		detail  string
		pending bool
	}{
		{
			name:    "a pending sign-in",
			app:     "jfa-go",
			steps:   []Step{{Name: "jellyfin/ready", Result: "ok"}, {Name: "jellyfin/login", Result: stepPending, Detail: detail}},
			step:    "jellyfin/login",
			detail:  detail,
			pending: true,
		},
		{
			name:  "a sign-in that works",
			app:   "jfa-go",
			steps: []Step{{Name: "jellyfin/login", Result: "ok"}},
		},
		{
			name:  "a session that failed instead",
			app:   "jfa-go",
			steps: []Step{{Name: "jellyfin/login", Result: "failed", Detail: "unreachable"}},
		},
		{
			name:  "a receipt from a box that ran no Jellyfin",
			app:   "jfa-go",
			steps: []Step{{Name: "sonarr/ready", Result: "ok"}},
		},
		{
			name:  "an app that keeps its own accounts",
			app:   "sonarr",
			steps: []Step{{Name: "jellyfin/login", Result: stepPending, Detail: detail}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			step, detail, pending := SignInPending(c.steps, c.app)
			if step != c.step || detail != c.detail || pending != c.pending {
				t.Fatalf("SignInPending = (%q, %q, %v), want (%q, %q, %v)",
					step, detail, pending, c.step, c.detail, c.pending)
			}
		})
	}
}

// Only an app with a sign-in row is asked about: the row's name is the receipt's.
func TestSignInRow(t *testing.T) {
	if row, ok := SignInRow("jfa-go"); !ok || row != "jellyfin/login" {
		t.Fatalf("SignInRow(jfa-go) = %q, %v", row, ok)
	}
	if row, ok := SignInRow("jellyfin"); ok {
		t.Fatalf("SignInRow(jellyfin) = %q, %v: the server keeps its own accounts", row, ok)
	}
}

// The row names the app its sign-in is about: the provider is the first word.
func TestSignInProvider(t *testing.T) {
	if provider, ok := SignInProvider("jfa-go"); !ok || provider != "jellyfin" {
		t.Fatalf("SignInProvider(jfa-go) = %q, %v", provider, ok)
	}
	if provider, ok := SignInProvider("jellyfin"); ok {
		t.Fatalf("SignInProvider(jellyfin) = %q, %v", provider, ok)
	}
}
