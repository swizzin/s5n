package update

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/hostroot"
)

func TestFileStateRoundTripsAndStartsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", FileName)
	store := FileState{Path: path}

	state, err := store.Load()
	if err != nil {
		t.Fatalf("Load on a box that never checked: %v", err)
	}
	if !state.LastCheck.IsZero() || state.LastStep != nil || len(state.Failed) != 0 {
		t.Fatalf("Load = %+v, want the zero state", state)
	}

	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	want := State{
		LastCheck: at,
		LastStep:  &StepRecord{From: "0.4.0", To: "0.5.0", At: at, Outcome: OutcomeFailed, Error: "health gate failed"},
		Failed:    []string{"0.5.0"},
	}
	if err := store.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("mode = %v, want 0600: the record is box's own state", mode)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !got.LastCheck.Equal(want.LastCheck) || got.LastStep == nil || !reflect.DeepEqual(*got.LastStep, *want.LastStep) {
		t.Fatalf("Load = %+v, want %+v", got, want)
	}
	if len(got.Failed) != 1 || got.Failed[0] != "0.5.0" {
		t.Fatalf("Failed = %v, want the recorded version", got.Failed)
	}
}

func TestFileStateLoadsARecordFromBeforeRevisionMovedAndGate(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	old := `{
  "lastCheck": "2026-01-02T03:04:05Z",
  "lastStep": {"from": "0.4.0", "to": "0.5.0", "at": "2026-01-02T03:04:05Z", "outcome": "failed", "error": "health gate failed"},
  "failed": ["0.5.0"]
}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := FileState{Path: path}.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.LastStep == nil || got.LastStep.To != "0.5.0" || got.LastStep.Outcome != OutcomeFailed {
		t.Fatalf("LastStep = %+v, want the failed step the old record held", got.LastStep)
	}
	if got.LastStep.Revision != 0 || got.LastStep.Gate != "" || len(got.LastStep.Moved) != 0 {
		t.Fatalf("LastStep = %+v, want the zero values the old record implies", got.LastStep)
	}
	if len(got.Failed) != 1 || got.Failed[0] != "0.5.0" {
		t.Fatalf("Failed = %v, want the recorded version kept", got.Failed)
	}
}

// A field a newer box added is not a malformed record: the box that reads it may be
// older, and its own fields are what it needs. A record that is not JSON at all, or a
// known field of the wrong type, is still refused.
func TestFileStateReadsARecordWithAFieldItDoesNotKnow(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	raw := `{"lastCheck":"2026-01-02T03:04:05Z","mystery":true}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := FileState{Path: path}.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.LastCheck.IsZero() {
		t.Fatal("the field this box knows was not read")
	}
	for _, bad := range []string{`{"lastCheck":`, `{"lastCheck":true}`} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (FileState{Path: path}).Load(); err == nil {
			t.Errorf("Load(%s) = nil error, want a refusal", bad)
		}
	}
}

func TestFilePathIsBesideTheClusterRecord(t *testing.T) {
	got := FilePath(hostroot.RecordPath)
	if want := hostroot.Dir + "/" + FileName; got != want {
		t.Fatalf("FilePath = %q, want %q", got, want)
	}
}

func TestFileStateRoundTripsHealth(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	store := FileState{Path: path}
	want := State{Health: map[string]AppHealth{
		"sonarr": {Ready: true},
		"radarr": {Ready: false, Reason: "restarting, 4 restarts"},
	}}
	if err := store.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(got.Health, want.Health) {
		t.Fatalf("Health = %+v, want %+v", got.Health, want.Health)
	}
}

// A skipped wake is recorded and read back, and a completed check answers it.
func TestStateSkipIsRecordedAndACheckClearsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	store := FileState{Path: path}
	at := time.Date(2026, 11, 30, 3, 12, 0, 0, time.UTC)
	skip := &Skip{At: at, Reason: "box preset was running"}
	if err := store.Save(State{LastCheck: at.Add(-time.Hour), Skipped: skip}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.Skipped == nil || !got.Skipped.At.Equal(at) || got.Skipped.Reason != skip.Reason {
		t.Fatalf("Skipped = %+v, want %+v", got.Skipped, skip)
	}
	got.Checked(at.Add(time.Minute))
	if got.Skipped != nil || !got.LastCheck.Equal(at.Add(time.Minute)) {
		t.Fatalf("Checked left %+v with lastCheck %v", got.Skipped, got.LastCheck)
	}
}

func TestStateDue(t *testing.T) {
	at := time.Date(2026, 11, 15, 3, 12, 0, 0, time.UTC)
	for _, c := range []struct {
		name     string
		last     time.Time
		now      time.Time
		interval time.Duration
		want     bool
	}{
		{"never checked", time.Time{}, at, time.Hour, true},
		{"half an interval later", at, at.Add(30 * time.Minute), time.Hour, false},
		{"exactly an interval later", at, at.Add(time.Hour), time.Hour, true},
		{"overdue", at, at.Add(90 * time.Minute), time.Hour, true},
		{"a clock that went backwards is not due yet", at, at.Add(-time.Hour), time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := State{LastCheck: c.last}
			if got := state.Due(c.now, c.interval); got != c.want {
				t.Fatalf("Due(%v, %v) = %v, want %v", c.now, c.interval, got, c.want)
			}
		})
	}
}
