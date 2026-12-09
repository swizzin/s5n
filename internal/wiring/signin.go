package wiring

import (
	"strings"
)

// signInRows is the receipt row each app that keeps no accounts of its own is signed
// in through: jfa-go's admin page is Jellyfin's accounts, and jellyfin.go:90 is the
// row a box that holds no password for the server writes.
var signInRows = map[string]string{
	"jfa-go": "jellyfin/login",
}

// SignInRow is the receipt row app's sign-in is read from; false for an app that
// keeps its own accounts.
func SignInRow(app string) (string, bool) {
	row, ok := signInRows[app]
	return row, ok
}

// SignInProvider is the app whose accounts app signs in to, the first word of its
// row; false for an app that keeps its own.
func SignInProvider(app string) (string, bool) {
	row, ok := SignInRow(app)
	if !ok {
		return "", false
	}
	provider, _, _ := strings.Cut(row, "/")
	return provider, true
}

// SignInPending reports app's sign-in as the receipt has it: the row's name and the
// Job's own sentence for it, which is the fix a person follows.
func SignInPending(steps []Step, app string) (step, detail string, pending bool) {
	row, ok := SignInRow(app)
	if !ok {
		return "", "", false
	}
	for _, s := range steps {
		if s.Name == row && s.Result == stepPending {
			return row, s.Detail, true
		}
	}
	return "", "", false
}
