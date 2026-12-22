package qbtconf

import (
	"strings"
	"testing"
)

const sampleConf = `[BitTorrent]
Session\Port=31111

[LegalNotice]
Accepted=false

[Meta]
MigrationVersion=12

[Preferences]
Connection\ResolvePeerCountries=true
General\Locale=en

[WebUI]
Address=*
Port=8080
ServerDomains=*
`

func TestHashVerify(t *testing.T) {
	h, err := Hash("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !Verify(h, "correct horse battery staple") {
		t.Fatal("fresh hash does not verify")
	}
	if Verify(h, "wrong") {
		t.Fatal("wrong password verified")
	}
	for _, bad := range []string{"", "nocolon", "!!!:???", "AAAA:BBBB"} {
		if Verify(bad, "whatever") {
			t.Fatalf("malformed hash %q verified", bad)
		}
	}
}

func TestHashFormat(t *testing.T) {
	h, err := Hash("pw")
	if err != nil {
		t.Fatal(err)
	}
	salt, key, ok := strings.Cut(h, ":")
	if !ok {
		t.Fatalf("hash %q has no separator", h)
	}
	if len(salt) != 24 { // 16 bytes, base64 with padding
		t.Fatalf("salt %q is not 16 base64-encoded bytes", salt)
	}
	if len(key) != 88 { // 64 bytes
		t.Fatalf("key is not 64 base64-encoded bytes: %q", key)
	}
}

func TestParseRenderRoundTrip(t *testing.T) {
	got := string(Parse([]byte(sampleConf)).Render())
	if got != sampleConf {
		t.Fatalf("round trip changed the document:\n--- want ---\n%s\n--- got ---\n%s", sampleConf, got)
	}
}

func TestSeal(t *testing.T) {
	out, changed, err := Seal([]byte(sampleConf), "admin", "s3cret", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("sealing a config without credentials reported no change")
	}
	doc := string(out)
	for _, want := range []string{
		"[LegalNotice]\nAccepted=true",
		"Username=admin",
		`Password_PBKDF2="@ByteArray(`,
		"CSRFProtection=true",
		"HostHeaderValidation=false",
		"LocalHostAuth=false",
		"AuthSubnetWhitelistEnabled=true",
		"AuthSubnetWhitelist=" + subnetListValue(defaultAuthBypass),
		"Port=8080",
		`Session\DefaultSavePath=/data/downloads`,
		`Session\UseCategoryPathsInManualMode=true`,
		"Session\\Port=31111", // untouched
		"MigrationVersion=12",
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("sealed config is missing %q:\n%s", want, doc)
		}
	}
	// Exactly one section per name: sealing must not duplicate [WebUI].
	if n := strings.Count(doc, "[WebUI]"); n != 1 {
		t.Fatalf("sealed config has %d [WebUI] sections", n)
	}
	value, ok := Parse(out).Get("WebUI", "Password_PBKDF2")
	if !ok {
		t.Fatal("Password_PBKDF2 not written")
	}
	hash, err := ParsePasswordValue(value)
	if err != nil {
		t.Fatalf("parse stored value: %v", err)
	}
	if !Verify(hash, "s3cret") {
		t.Fatal("stored hash does not verify the sealed password")
	}

	// Second run: nothing to do, and the file is returned untouched.
	again, changed, err := Seal(out, "admin", "s3cret", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("re-sealing the same credentials reported a change")
	}
	if string(again) != doc {
		t.Fatal("re-sealing rewrote the file")
	}

	// A different password is a real change, and the old hash stops verifying.
	rotated, changed, err := Seal(out, "admin", "newpass", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("rotating the password reported no change")
	}
	rotatedValue, ok := Parse(rotated).Get("WebUI", "Password_PBKDF2")
	if !ok {
		t.Fatal("no Password_PBKDF2 in rotated config")
	}
	hash = mustParseValue(t, rotatedValue)
	if Verify(hash, "s3cret") {
		t.Fatal("old password still verifies after rotation")
	}
	if !Verify(hash, "newpass") {
		t.Fatal("new password does not verify after rotation")
	}
}

func mustParseValue(t *testing.T, v string) string {
	t.Helper()
	h, err := ParsePasswordValue(v)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestSealCreatesMissingFile(t *testing.T) {
	out, changed, err := Seal(nil, "admin", "pw", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("sealing an absent config reported no change")
	}
	if !strings.HasPrefix(string(out), "[WebUI]\nUsername=admin\n") {
		t.Fatalf("unexpected document:\n%s", out)
	}
}

// preBypassConfig is a config with the login required everywhere and the
// whitelist off, holding an already-sealed credential.
func preBypassConfig(t *testing.T, password string) (conf []byte, hash string) {
	t.Helper()
	hash, err := Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(`[LegalNotice]
Accepted=true

[Preferences]
Session\DefaultSavePath=/data/downloads
Session\TempPath=/data/downloads/temp
Session\UseCategoryPathsInManualMode=true

[WebUI]
Address=*
AuthSubnetWhitelistEnabled=false
CSRFProtection=false
HostHeaderValidation=false
LocalHostAuth=false
Password_PBKDF2=` + PasswordValue(hash) + `
Port=8080
ServerDomains=*
Username=admin
`), hash
}

// The bypass is the release's login story (docs/box.md): loopback skipped, the
// private ranges listed, and the list in the form QSettings reads as a
// QStringList rather than one quoted string.
func TestSealBypassesTheLoginForPrivateAddresses(t *testing.T) {
	const password = "s3cret"
	want := strings.Join([]string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7"}, ", ")
	if got := subnetListValue(defaultAuthBypass); got != want {
		t.Fatalf("subnetListValue(defaultAuthBypass) = %q, want %q", got, want)
	}

	old, storedHash := preBypassConfig(t, password)
	for name, existing := range map[string][]byte{
		"no file at all":                nil,
		"a file from before the bypass": old,
	} {
		out, changed, err := Seal(existing, "admin", password, 8080, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !changed {
			t.Fatalf("%s: sealing reported no change", name)
		}
		doc := string(out)
		if wantLine := "AuthSubnetWhitelist=" + want; !strings.Contains(doc, wantLine+"\n") {
			t.Fatalf("%s: sealed config has no unquoted %q:\n%s", name, wantLine, doc)
		}
		parsed := Parse(out)
		for key, wantValue := range map[string]string{
			"AuthSubnetWhitelistEnabled": "true",
			"AuthSubnetWhitelist":        want,
			"LocalHostAuth":              "false",
		} {
			if got, ok := parsed.Get("WebUI", key); !ok || got != wantValue {
				t.Fatalf("%s: WebUI/%s = %q (present %v), want %q", name, key, got, ok, wantValue)
			}
		}

		// Sealing runs on every pod start, so a second pass must be a byte-for-byte
		// no-op.
		again, changed, err := Seal(out, "admin", password, 8080, nil)
		if err != nil {
			t.Fatalf("%s: re-seal: %v", name, err)
		}
		if changed || string(again) != doc {
			t.Fatalf("%s: re-sealing rewrote the file (changed=%v)", name, changed)
		}
	}

	// The stored credential is reused rather than re-minted: a new salt on every
	// start would rewrite the file forever.
	out, _, err := Seal(old, "admin", password, 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	stored, ok := Parse(out).Get("WebUI", "Password_PBKDF2")
	if !ok {
		t.Fatal("sealed config lost Password_PBKDF2")
	}
	if !strings.Contains(stored, storedHash) {
		t.Fatalf("sealing replaced the stored hash: %q does not carry %q", stored, storedHash)
	}
}

// A config an earlier release sealed carries CSRFProtection=false, and the WebUI's own
// login is skipped for the Gateway's address, so the edge's cookie is all that stands
// between a same-site page and the API: the upgrade has to flip the key.
func TestSealTurnsCSRFProtectionOn(t *testing.T) {
	old, _ := preBypassConfig(t, "s3cret")
	out, changed, err := Seal(old, "admin", "s3cret", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("sealing a config from before the change reported no change")
	}
	if got, ok := Parse(out).Get("WebUI", "CSRFProtection"); !ok || got != "true" {
		t.Fatalf("WebUI/CSRFProtection = %q (present %v), want true", got, ok)
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"admin":   "admin",
		"":        `""`,
		"a b":     `"a b"`,
		"@x":      `"@x"`,
		`a"b`:     `"a\"b"`,
		`a\b`:     `"a\\b"`,
		"plain-1": "plain-1",
	} {
		if got := quote(in); got != want {
			t.Errorf("quote(%q) = %s, want %s", in, got, want)
		}
		if got := Unquote(quote(in)); got != in {
			t.Errorf("Unquote(quote(%q)) = %q", in, got)
		}
	}
}

// qBittorrent 5.3 reads the session's paths from [BitTorrent] (sessionimpl.cpp:610-613
// at release-5.3.1). Seal writes the save root and category-path mode there so the
// first start already holds the data contract, and never the incomplete directory:
// that one is the operator's, and a migrated one is kept.
func TestSealWritesTheSessionKeysQbittorrentReads(t *testing.T) {
	existing := []byte("[BitTorrent]\nSession\\TempPath=/data/downloads/incomplete\nSession\\TempPathEnabled=true\n")
	out, _, err := Seal(existing, "admin", "s3cret", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc := Parse(out)
	for key, want := range map[string]string{
		`Session\DefaultSavePath`:              "/data/downloads",
		`Session\UseCategoryPathsInManualMode`: "true",
		`Session\TempPath`:                     "/data/downloads/incomplete",
		`Session\TempPathEnabled`:              "true",
	} {
		if got, ok := doc.Get("BitTorrent", key); !ok || got != want {
			t.Errorf("[BitTorrent] %s = %q (present %v), want %q", key, got, ok, want)
		}
	}
	if _, ok := doc.Get("Preferences", `Session\TempPath`); ok {
		t.Errorf("Seal wrote [Preferences] Session\\TempPath, a key qBittorrent 5 never reads:\n%s", out)
	}
}

// The 10 Gbit libtorrent 2.1 builds are seeded with a 512 MiB disk queue, and only
// where the file has none: a value there is the person's, or an earlier seed's, and
// box never replaces or removes one, not even when the variant changes.
func TestSeedWritesTheDiskQueueSizeOnlyWhereTheFileHasNone(t *testing.T) {
	const size = 536870912 // 512 MiB
	out, changed := Seed([]byte(sampleConf), size)
	if !changed {
		t.Fatal("a file with no Session\\DiskQueueSize was not seeded")
	}
	if v, ok := Parse(out).Get("BitTorrent", `Session\DiskQueueSize`); !ok || v != "536870912" {
		t.Fatalf("[BitTorrent] Session\\DiskQueueSize = %q (present %v), want 536870912:\n%s", v, ok, out)
	}
	if !strings.Contains(string(out), `Session\Port=31111`) || !strings.Contains(string(out), "MigrationVersion=12") {
		t.Fatalf("seeding dropped a key the file had:\n%s", out)
	}
	if n := strings.Count(string(out), "[BitTorrent]"); n != 1 {
		t.Fatalf("seeded config has %d [BitTorrent] sections", n)
	}
	if again, changed := Seed(out, size); changed || string(again) != string(out) {
		t.Fatalf("a second run re-seeded a file that already holds the value:\n%s", again)
	}

	// Every value a file already holds is kept, byte for byte: one the person chose,
	// one an earlier seed wrote, and one this tool cannot read.
	for _, value := range []string{"1", "1048576", "536870912", "5368709120", "not a number", ""} {
		held := "[BitTorrent]\nSession\\DiskQueueSize=" + value + "\n\n[WebUI]\nPort=8080\n"
		got, changed := Seed([]byte(held), size)
		if changed {
			t.Errorf("a value of its own (%q) was seeded over:\n%s", value, got)
		}
		if string(got) != held {
			t.Errorf("a value of its own (%q) was rewritten: %q", value, got)
		}
	}

	// A variant that seeds nothing writes nothing, whatever the file holds.
	for _, conf := range []string{"", sampleConf} {
		got, changed := Seed([]byte(conf), 0)
		if changed || string(got) != conf {
			t.Errorf("a run with no seed rewrote the file: %q", got)
		}
	}
}

// Seal owns what the data contract needs on every start; the seed is a variant's tuning
// and belongs to Seed, so a variant that seeds nothing keeps qBittorrent's own default.
func TestSealLeavesTheDiskQueueSizeAlone(t *testing.T) {
	held := "[BitTorrent]\nSession\\DiskQueueSize=1048576\n"
	out, _, err := Seal([]byte(held), "admin", "pw", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := Parse(out).Get("BitTorrent", `Session\DiskQueueSize`); !ok || v != "1048576" {
		t.Fatalf("Seal replaced a disk queue size: %q (present %v)\n%s", v, ok, out)
	}
	fresh, _, err := Seal(nil, "admin", "pw", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := Parse(fresh).Get("BitTorrent", `Session\DiskQueueSize`); ok {
		t.Fatalf("Seal wrote a disk queue size:\n%s", fresh)
	}
}

func TestSealDropsTheOldWebUIKeysAnUpgradeWouldCopyBack(t *testing.T) {
	const swizzin = "[Meta]\nMigrationVersion=8\n\n[Preferences]\nGeneral\\Locale=en\nWebUI\\Address=127.0.0.1\nWebUI\\Port=10466\nWebUI\\Username=alice\nWebUI\\Password_PBKDF2=\"@ByteArray(a:b)\"\nWebUI\\BanDuration=60\n"
	out, changed, err := Seal([]byte(swizzin), "admin", "s3cret", 8080, nil)
	if err != nil || !changed {
		t.Fatalf("changed %v, err %v", changed, err)
	}
	for _, gone := range []string{`WebUI\Address`, `WebUI\Port`, `WebUI\Username`, `WebUI\Password_PBKDF2`} {
		if strings.Contains(string(out), gone) {
			t.Errorf("%s is still there:\n%s", gone, out)
		}
	}
	for _, kept := range []string{`WebUI\BanDuration=60`, `General\Locale=en`, "Address=*", "Port=8080"} {
		if !strings.Contains(string(out), kept) {
			t.Errorf("%s is missing:\n%s", kept, out)
		}
	}
	if _, again, err := Seal(out, "admin", "s3cret", 8080, nil); err != nil || again {
		t.Fatalf("a second seal changed the file (%v, %v)", again, err)
	}
}
