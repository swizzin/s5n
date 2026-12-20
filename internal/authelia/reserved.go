package authelia

import (
	"sort"

	"github.com/swizzin/s5n/internal/seedbox"
)

// ReservedEscapesRegexps is the RE2 expressions for the path shapes the Gateway
// refuses: a reserved percent-escape directly after a client path, where Envoy's
// segment-prefix match would otherwise miss the client route while Authelia
// decodes the escape and exempts the path. Escapes later in a path are ordinary
// application content and pass. Catalog validation refuses clientPaths on a
// host-exposed app, so every client path sits under "/" + the instance name.
//
// One expression per client path keeps each under Envoy's CEL regex size limit.
func ReservedEscapesRegexps(instances []seedbox.Instance, clientPaths map[string][]string) []string {
	seen := map[string]struct{}{}
	for _, inst := range instances {
		if inst.NoRoute {
			continue
		}
		for _, p := range clientPaths[inst.App] {
			seen[regexpQuote("/"+inst.Name+p)] = struct{}{}
		}
	}
	prefixes := make([]string, 0, len(seen))
	for prefix := range seen {
		prefixes = append(prefixes, prefix)
	}
	sort.Strings(prefixes)
	if len(prefixes) == 0 {
		return []string{`^/__no_client_path__(%3[fF]|%23|%3[bB])`}
	}
	patterns := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		patterns = append(patterns, `^`+prefix+`(%3[fF]|%23|%3[bB])`)
	}
	return patterns
}
