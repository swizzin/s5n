package nzhconf

import "testing"

// The hidden values are what encrypt writes:
// https://github.com/theotherp/nzbhydra2/blob/v9.6.0/core/src/main/java/org/nzbhydra/config/sensitive/SensitiveDataObfuscator.java
func TestHiddenSettingsReadAndWriteAsNZBHydra2Does(t *testing.T) {
	for plain, hidden := range map[string]string{
		"http://127.0.0.1:65080/sabnzbd/":   "{OBF}GtWlWNv4z6nyCB2Jy2baKo9VNf1yR1RMpf5i24RNspo=",
		"http://user:p%40ss@localhost:6789": "{OBF}P+mV7VOozx5lo+6HaR+5133XVLm3RaSoCdM3jN1cQYGE2v9z6VlNDQRf46blKVOo",
	} {
		got, was, err := Reveal(hidden)
		if err != nil || !was || got != plain {
			t.Errorf("Reveal(%q) = %q, %v, %v, want %q", hidden, got, was, err, plain)
		}
		if got, err := Hide(plain); err != nil || got != hidden {
			t.Errorf("Hide(%q) = %q, %v, want %q", plain, got, err, hidden)
		}
	}
	if got, was, err := Reveal("http://sab:8080"); err != nil || was || got != "http://sab:8080" {
		t.Errorf("a plain value read as %q, %v, %v", got, was, err)
	}
	for _, bad := range []string{"{OBF}", "{OBF}not base64", "{OBF}YWJj", "{OBF}AAAAAAAAAAAAAAAAAAAAAA=="} {
		if got, _, err := Reveal(bad); err == nil {
			t.Errorf("Reveal(%q) = %q, want an error", bad, got)
		}
	}
}
