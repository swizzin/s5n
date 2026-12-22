// Package qbtconf writes qBittorrent's qBittorrent.conf: the WebUI section an init
// container seeds before the app's first start (credentials, the data contract's save
// paths and the subnets its login skips), and the tuning a preset replaces while the app
// is stopped.
//
// qBittorrent 5 stores the password as a QSettings QByteArray holding
// PBKDF2-HMAC-SHA512(password, 16-byte salt, 100000 iterations, 64 bytes):
// `Password_PBKDF2="@ByteArray(<salt-b64>:<hash-b64>)"`. The layout is verified
// against src/base/utils/password.cpp and src/base/preferences.cpp upstream.
package qbtconf

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/apps"
)

// saveRoot is where uncategorised torrents go; internal/apps.SaveRoot is the
// one place the path is defined.
const saveRoot = apps.SaveRoot

const (
	// Iterations and key length are fixed by qBittorrent; changing either makes
	// every stored login fail.
	Iterations = 100000
	KeyLength  = 64
	SaltLength = 16
)

// defaultAuthBypass is what a plain `helm install` gets: no box ran to read the
// cluster, so the WebUI keeps admitting the private ranges it always has.
var defaultAuthBypass = []string{
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"100.64.0.0/10",
	"fc00::/7",
}

// BypassSubnets is qBittorrent's login-skip list for a cluster: podCIDRs with
// every hostAddrs address carved out, as the smallest set of prefixes covering
// the rest. A host process reaches a pod from an address inside the pod network,
// so the host's own source is not admitted.
func BypassSubnets(podCIDRs, hostAddrs []string) ([]string, error) {
	excluded := make(map[netip.Addr]bool, len(hostAddrs))
	for _, raw := range hostAddrs {
		addr, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("host address %q: %w", raw, err)
		}
		excluded[addr.Unmap()] = true
	}
	seen := map[netip.Prefix]bool{}
	var networks []netip.Prefix
	for _, raw := range podCIDRs {
		p, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("pod network %q: %w", raw, err)
		}
		p = p.Masked()
		if seen[p] {
			continue
		}
		seen[p] = true
		networks = append(networks, p)
	}
	sort.Slice(networks, func(i, j int) bool { return prefixesLess(networks[i], networks[j]) })
	out := make([]netip.Prefix, 0, len(networks))
	for _, p := range networks {
		out = append(out, subtract(p, excluded)...)
	}
	sort.Slice(out, func(i, j int) bool { return prefixesLess(out[i], out[j]) })
	if len(out) == 0 {
		return nil, nil
	}
	list := make([]string, 0, len(out))
	for _, p := range out {
		list = append(list, p.String())
	}
	return list, nil
}

// subtract returns the prefixes that cover p except the excluded addresses.
func subtract(p netip.Prefix, excluded map[netip.Addr]bool) []netip.Prefix {
	hit := false
	for addr := range excluded {
		if p.Contains(addr) {
			hit = true
			break
		}
	}
	if !hit {
		return []netip.Prefix{p}
	}
	if p.IsSingleIP() {
		return nil
	}
	lo := netip.PrefixFrom(p.Addr(), p.Bits()+1)
	hi := netip.PrefixFrom(upperHalf(p), p.Bits()+1)
	return append(subtract(lo, excluded), subtract(hi, excluded)...)
}

// upperHalf is the address one past the half-way point of p: the start of the
// prefix's other child.
func upperHalf(p netip.Prefix) netip.Addr {
	bit := p.Addr().BitLen() - p.Bits() - 1
	if p.Addr().Is4() {
		b := p.Addr().As4()
		var out [4]byte
		binary.BigEndian.PutUint32(out[:], binary.BigEndian.Uint32(b[:])+uint32(1)<<uint(bit))
		return netip.AddrFrom4(out)
	}
	b := p.Addr().As16()
	hi := binary.BigEndian.Uint64(b[:8])
	lo := binary.BigEndian.Uint64(b[8:])
	if bit >= 64 {
		hi += uint64(1) << uint(bit-64)
	} else {
		lo += uint64(1) << uint(bit)
	}
	var out [16]byte
	binary.BigEndian.PutUint64(out[:8], hi)
	binary.BigEndian.PutUint64(out[8:], lo)
	return netip.AddrFrom16(out)
}

func prefixesLess(a, b netip.Prefix) bool {
	if c := a.Addr().Compare(b.Addr()); c != 0 {
		return c < 0
	}
	return a.Bits() < b.Bits()
}

// loginBypass is the list Seal writes: the caller's, or the default when there is
// none, with every entry masked to its network and duplicates dropped.
// LoginBypass is the effective list an app's login skip runs with: the chart's derived
// subnets, or the private ranges a plain install keeps when none reached it. Deluge's
// web UI takes the same list, because one box cannot have two skip lists.
func LoginBypass(given []string) ([]string, error) { return loginBypass(given) }

func loginBypass(given []string) ([]string, error) {
	if len(given) == 0 {
		return defaultAuthBypass, nil
	}
	seen := map[netip.Prefix]bool{}
	var list []string
	for _, raw := range given {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		p, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return nil, fmt.Errorf("login-skip subnet %q: %w", raw, err)
		}
		p = p.Masked()
		if seen[p] {
			continue
		}
		seen[p] = true
		list = append(list, p.String())
	}
	if len(list) == 0 {
		return defaultAuthBypass, nil
	}
	return list, nil
}

// subnetListValue renders the login-skip list as QSettings writes a QStringList:
// joined with ", ", unquoted, because Qt quotes only an element containing ';',
// ',' or '=' (qsettings.cpp, iniEscapedStringList). Quoting it whole would read
// back as one bogus subnet.
func subnetListValue(subnets []string) string {
	return strings.Join(subnets, ", ")
}

// Hash derives the qBittorrent password hash in its on-disk form
// ("<salt-b64>:<hash-b64>") using a fresh random salt.
func Hash(password string) (string, error) {
	salt := make([]byte, SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("read salt: %w", err)
	}
	return HashWithSalt(password, salt)
}

// HashWithSalt is Hash with a caller-supplied salt.
func HashWithSalt(password string, salt []byte) (string, error) {
	key, err := pbkdf2.Key(sha512.New, password, salt, Iterations, KeyLength)
	if err != nil {
		return "", fmt.Errorf("pbkdf2: %w", err)
	}
	return base64.StdEncoding.EncodeToString(salt) + ":" + base64.StdEncoding.EncodeToString(key), nil
}

// Verify reports whether password produces the given hash. Malformed hashes are
// never valid.
func Verify(hash, password string) bool {
	saltB64, keyB64, ok := strings.Cut(hash, ":")
	if !ok {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(saltB64)
	if err != nil || len(salt) != SaltLength {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil || len(want) != KeyLength {
		return false
	}
	got, err := pbkdf2.Key(sha512.New, password, salt, Iterations, KeyLength)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// quote renders a value for a QSettings INI file: plain when it is safe unquoted,
// otherwise wrapped in double quotes with embedded quotes and backslashes escaped.
func quote(v string) string {
	if v != "" && !strings.ContainsAny(v, "\"'\\ \t\n,;@[]") {
		return v
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(v) + `"`
}

// Unquote reads a QSettings INI value as the app wrote it: Qt quotes only what
// it has to. Every reader of a stored path or list goes through it, so
// discovery and the rewriter cannot disagree.
func Unquote(raw string) string {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return raw
	}
	inner := raw[1 : len(raw)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' || i+1 == len(inner) {
			b.WriteByte(inner[i])
			continue
		}
		i++
		switch inner[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		default:
			b.WriteByte(inner[i])
		}
	}
	return b.String()
}

// PasswordValue is the exact text after "Password_PBKDF2=" so that
// qBittorrent reads the hash back as a QByteArray.
func PasswordValue(hash string) string {
	return quote("@ByteArray(" + hash + ")")
}

// ParsePasswordValue extracts the hash from a stored Password_PBKDF2 value,
// accepting the quoted @ByteArray form and a bare hash.
func ParsePasswordValue(value string) (string, error) {
	v := Unquote(strings.TrimSpace(value))
	if strings.HasPrefix(v, "@ByteArray(") {
		if !strings.HasSuffix(v, ")") {
			return "", fmt.Errorf("malformed @ByteArray value %q", v)
		}
		v = strings.TrimSuffix(strings.TrimPrefix(v, "@ByteArray("), ")")
	}
	if _, _, ok := strings.Cut(v, ":"); !ok {
		return "", fmt.Errorf("value %q is not a salt:hash pair", v)
	}
	return v, nil
}

// section is one INI section with its lines preserved verbatim.
type section struct {
	name  string
	lines []string
}

// Document is a line-preserving INI document: everything the caller did not
// change is written back byte for byte, so comments, ordering and keys written
// by qBittorrent itself survive.
type Document struct {
	prefix []string // lines before the first section header
	secs   []section
}

// Parse reads an INI document. Invalid lines are kept as-is: the file belongs
// to qBittorrent, and this tool only edits a few keys.
func Parse(data []byte) *Document {
	doc := &Document{}
	var cur *section
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			doc.secs = append(doc.secs, section{name: strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]")})
			cur = &doc.secs[len(doc.secs)-1]
			continue
		}
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			if cur == nil {
				doc.prefix = append(doc.prefix, line)
			} else {
				cur.lines = append(cur.lines, line)
			}
			continue
		}
		key, _, ok := strings.Cut(trimmed, "=")
		if ok && strings.TrimSpace(key) != "" {
			if cur == nil {
				doc.secs = append(doc.secs, section{})
				cur = &doc.secs[len(doc.secs)-1]
			}
			cur.lines = append(cur.lines, line)
			continue
		}
		if cur == nil {
			doc.prefix = append(doc.prefix, line)
			continue
		}
		cur.lines = append(cur.lines, line)
	}
	// Blank lines at section edges are trimmed so Render can emit one separator;
	// interior ones are kept.
	for i := range doc.secs {
		lines := doc.secs[i].lines
		for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
			lines = lines[1:]
		}
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		doc.secs[i].lines = lines
	}
	for len(doc.prefix) > 0 && strings.TrimSpace(doc.prefix[len(doc.prefix)-1]) == "" {
		doc.prefix = doc.prefix[:len(doc.prefix)-1]
	}
	return doc
}

func (d *Document) find(name string) *section {
	for i := range d.secs {
		if d.secs[i].name == name {
			return &d.secs[i]
		}
	}
	return nil
}

// Get returns the raw value of a key in a section.
func (d *Document) Get(sectionName, key string) (string, bool) {
	s := d.find(sectionName)
	if s == nil {
		return "", false
	}
	for _, line := range s.lines {
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

// Set writes key = value in a section, replacing an existing key in place or
// appending it, creating the section when needed.
func (d *Document) Set(sectionName, key, value string) {
	s := d.find(sectionName)
	if s == nil {
		d.secs = append(d.secs, section{name: sectionName})
		s = &d.secs[len(d.secs)-1]
	}
	for i, line := range s.lines {
		k, _, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == key {
			s.lines[i] = key + "=" + value
			return
		}
	}
	s.lines = append(s.lines, key+"="+value)
}

// Delete removes a key's line from a section and reports whether it was there. An empty
// section keeps its header: the file is qBittorrent's, and only the named key was box's
// to remove.
func (d *Document) Delete(sectionName, key string) bool {
	s := d.find(sectionName)
	if s == nil {
		return false
	}
	for i, line := range s.lines {
		k, _, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		s.lines = append(s.lines[:i], s.lines[i+1:]...)
		return true
	}
	return false
}

// Render serialises the document with one blank line between sections and a
// final newline, matching what qBittorrent writes itself.
func (d *Document) Render() []byte {
	var b strings.Builder
	for _, line := range d.prefix {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	if len(d.prefix) > 0 && len(d.secs) > 0 {
		b.WriteByte('\n')
	}
	for i, s := range d.secs {
		if i > 0 {
			b.WriteByte('\n')
		}
		if s.name != "" {
			b.WriteString("[" + s.name + "]\n")
		}
		for _, line := range s.lines {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return []byte(b.String())
}

// The two booleans as QSettings spells them.
const (
	iniTrue  = "true"
	iniFalse = "false"
)

// Seal writes the WebUI section qBittorrent should run with. The image only
// generates its config when none exists, so the init container is the authority:
// a file seeded with nothing but credentials would leave the rest to the build's
// defaults. A stored credential for the same password is reused, so a start
// rewrites nothing. An empty authBypass keeps the default private ranges.
func Seal(existing []byte, username, password string, port int, authBypass []string) (out []byte, changed bool, err error) {
	doc := Parse(existing)
	bypass, err := loginBypass(authBypass)
	if err != nil {
		return nil, false, err
	}

	storedHash := ""
	if v, ok := doc.Get("WebUI", "Password_PBKDF2"); ok {
		if h, perr := ParsePasswordValue(v); perr == nil && Verify(h, password) {
			storedHash = h
		}
	}

	desired := []struct{ section, key, value string }{
		{"WebUI", "Username", quote(username)},
		// The data contract: qBittorrent defaults its save path onto the config
		// volume and ignores a category's path unless manual-mode category paths
		// are on, so a download would never be hardlinkable. The session reads both
		// from [BitTorrent] (sessionimpl.cpp:610,613 at release-5.3.1). The
		// incomplete directory is the operator's and is never written: absent, it
		// defaults to <save path>/temp.
		{"BitTorrent", `Session\DefaultSavePath`, saveRoot},
		{"BitTorrent", `Session\UseCategoryPathsInManualMode`, iniTrue},
		{"WebUI", "Address", "*"},
		{"WebUI", "Port", strconv.Itoa(port)},
		{"WebUI", "ServerDomains", "*"},
		// The WebUI answers Envoy, which forwards the request's own Host; host
		// validation here would reject a caller the subnet whitelist admits.
		{"WebUI", "HostHeaderValidation", iniFalse},
		// qBittorrent can't switch its login off, so it skips it instead: for
		// loopback (port-forward) and for the subnets the chart hands in. Box
		// derives those as the cluster's pod network minus this host's address.
		{"WebUI", "LocalHostAuth", iniFalse},
		{"WebUI", "AuthSubnetWhitelistEnabled", iniTrue},
		{"WebUI", "AuthSubnetWhitelist", subnetListValue(bypass)},
		// A same-site page holding the edge's cookie could POST here, the WebUI's own
		// login being skipped for the Gateway's address; a client with neither Origin
		// nor Referer passes (src/webui/webapplication.cpp:969 at release-5.3.1).
		{"WebUI", "CSRFProtection", iniTrue},
		{"LegalNotice", "Accepted", iniTrue},
	}
	if storedHash != "" {
		desired = append(desired, struct{ section, key, value string }{
			"WebUI", "Password_PBKDF2", PasswordValue(storedHash),
		})
	}

	legacy := dropLegacyWebUI(doc)
	unchanged := storedHash != "" && !legacy
	for _, d := range desired {
		if !unchanged {
			break
		}
		if v, ok := doc.Get(d.section, d.key); !ok || v != d.value {
			unchanged = false
		}
	}
	if unchanged {
		return existing, false, nil
	}

	if storedHash == "" {
		hash, herr := Hash(password)
		if herr != nil {
			return nil, false, herr
		}
		desired = append(desired, struct{ section, key, value string }{
			"WebUI", "Password_PBKDF2", PasswordValue(hash),
		})
	}
	for _, d := range desired {
		doc.Set(d.section, d.key, d.value)
	}
	return doc.Render(), true, nil
}

// qBittorrent's settings upgrade copies [Preferences] WebUI\\* over [WebUI], so an old
// address, port or login would replace the ones above at the first start
// (https://github.com/qbittorrent/qBittorrent/blob/release-5.3.1/src/app/upgrade.cpp#L579).
func dropLegacyWebUI(doc *Document) bool {
	dropped := false
	for _, key := range []string{
		"Enabled", "Address", "Port", "Username", "Password_PBKDF2", "ServerDomains", "HostHeaderValidation",
		"LocalHostAuth", "AuthSubnetWhitelistEnabled", "AuthSubnetWhitelist", "CSRFProtection", `HTTPS\Enabled`,
	} {
		if doc.Delete("Preferences", `WebUI\`+key) {
			dropped = true
		}
	}
	return dropped
}

// Seed writes the tuning a variant was measured with into qBittorrent.conf, only where
// the file has no value of its own: one there is the person's, or an earlier seed's, so it
// stays and a later variant change keeps it (docs/box.md, "qBittorrent's own builds").
//
// Today that is [BitTorrent] Session\DiskQueueSize, which qBittorrent passes to libtorrent
// as max_queued_disk_bytes (src/base/bittorrent/sessionimpl.cpp:2120 at release-5.3.1), the
// size of 2.1's write cache (src/pread_disk_io.cpp:497 at v2.1.3). A size of 0 seeds nothing.
func Seed(existing []byte, diskQueueSize int64) (out []byte, changed bool) {
	if diskQueueSize <= 0 {
		return existing, false
	}
	doc := Parse(existing)
	if _, ok := doc.Get("BitTorrent", keyDiskQueueSize); ok {
		return existing, false
	}
	doc.Set("BitTorrent", keyDiskQueueSize, strconv.FormatInt(diskQueueSize, 10))
	return doc.Render(), true
}
