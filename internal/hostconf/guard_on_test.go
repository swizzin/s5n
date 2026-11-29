package hostconf

import (
	"strings"
	"testing"
	"time"
)

func TestSetGuardOnNamesTheReleaseAndKeepsEveryOtherByte(t *testing.T) {
	src := Template()
	out, err := SetGuardOn(src, "0.6.2")
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	if !strings.HasPrefix(text, string(src)) {
		t.Fatalf("the bytes before the guard changed:\n%s", text)
	}
	want := "guard:\n" +
		"  # box 0.6.2 turned this on: set host: off and run `sudo box bootstrap` to turn it off\n" +
		"  host: on\n"
	if !strings.HasSuffix(text, want) {
		t.Fatalf("the guard block is not the one comment and line:\n%s", text)
	}
	cfg, err := parse(FileName, out)
	if err != nil {
		t.Fatalf("the file box wrote does not parse: %v", err)
	}
	if !cfg.GuardSet || !cfg.Guard {
		t.Fatalf("the written answer reads back as %+v", cfg)
	}
	// The template's own answers survive: the guard block is the only addition.
	if !cfg.Timer || cfg.Interval != time.Hour || cfg.HoldBox || cfg.NoticeURL != "" {
		t.Errorf("the rest of the file changed: %+v", cfg)
	}
}

func TestSetGuardOnUsesASectionThatIsAlreadyThere(t *testing.T) {
	src := []byte("notices:\n  url: \"\"\n\nguard:\n")
	out, err := SetGuardOn(src, "0.6.2")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(out), "guard:\n"); got != 1 {
		t.Fatalf("the file has %d guard sections:\n%s", got, out)
	}
	cfg, err := parse(FileName, out)
	if err != nil {
		t.Fatalf("the file box wrote does not parse: %v", err)
	}
	if !cfg.GuardSet || !cfg.Guard {
		t.Fatalf("the written answer reads back as %+v", cfg)
	}
}

// The file is the record: an answer root gave is never rewritten by an update.
func TestSetGuardOnRefusesAFileThatAlreadyAnswers(t *testing.T) {
	for _, body := range []string{"guard:\n  host: on\n", "guard:\n  host: off\n"} {
		if _, err := SetGuardOn([]byte(body), "0.6.2"); err == nil {
			t.Errorf("%q was answered over", body)
		}
	}
}

func TestSetGuardOnRefusesAFileItCannotRead(t *testing.T) {
	if _, err := SetGuardOn([]byte("update:\n  timer: sometimes\n"), "0.6.2"); err == nil {
		t.Fatal("a file with a key box cannot read was written into")
	}
}
