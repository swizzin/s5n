// Package commonpw is the list of passwords box will not set as a login: the ten
// thousand most common, embedded so a host needs no network to check one. See
// README.md for the file's source, commit and licence.
package commonpw

import (
	_ "embed"
	"strings"
	"sync"
)

//go:embed top-10000.txt
var list string

// entries is the file as a set, built once and compared without case: the list
// carries the same password in more than one case, so folding is what makes
// "PASSWORD" and "password" one entry.
var entries = sync.OnceValue(func() map[string]struct{} {
	lines := strings.Split(strings.TrimSpace(list), "\n")
	set := make(map[string]struct{}, len(lines))
	for _, line := range lines {
		set[strings.ToLower(line)] = struct{}{}
	}
	return set
})

// Is reports whether password is one of the list's entries, whatever its case.
func Is(password string) bool {
	_, ok := entries()[strings.ToLower(password)]
	return ok
}

// Len is how many lines the embedded file holds.
func Len() int { return strings.Count(strings.TrimSpace(list), "\n") + 1 }
