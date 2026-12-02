package notice

import (
	"strings"
	"testing"
)

// An update turns the guard on without anyone answering, so the one notice it
// posts says what it did and where the way back is; a failure says what it could
// not do and that the update carried on.
func TestGuardNotice(t *testing.T) {
	o := Options{Box: "box.example.com", Seedbox: "seedbox"}
	on := Guard(o, true, "")
	if on.Event != EventGuard {
		t.Errorf("event = %q, want %q", on.Event, EventGuard)
	}
	want := "box.example.com: host guard on: this update turned it on, so no host process reaches an app without the login; set guard.host to off in box.yaml and run `sudo box bootstrap` to turn it off"
	if on.Text != want || on.Content != want {
		t.Errorf("text = %q, want %q", on.Text, want)
	}
	if on.Command != "sudo box bootstrap" {
		t.Errorf("command = %q, want the one that turns it off", on.Command)
	}

	failed := Guard(o, false, "operation not permitted")
	if failed.Event != EventGuard {
		t.Errorf("event = %q, want %q", failed.Event, EventGuard)
	}
	if failed.Error != "operation not permitted" {
		t.Errorf("error = %q, want the reason", failed.Error)
	}
	if !strings.Contains(failed.Text, "not on") || !strings.Contains(failed.Text, "next run tries again") {
		t.Errorf("text = %q, want the fact and the next run", failed.Text)
	}
	if failed.Content != failed.Text {
		t.Errorf("content = %q, want the same sentence", failed.Content)
	}
}
