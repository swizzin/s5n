package main

import (
	"context"
	"flag"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/attention"
	"github.com/swizzin/s5n/internal/notice"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/update"
)

// updateFlagsFor is addUpdateFlags over a fresh flag set, as runUpdate parses it.
func updateFlagsFor(t *testing.T) *updateFlags {
	t.Helper()
	return addUpdateFlags(flag.NewFlagSet("update", flag.ContinueOnError))
}

func TestRunOptionsCarriesAChangedGrantAnswer(t *testing.T) {
	o := updateFlagsFor(t)
	if o.runOptions(release.Options{}, false).GrantAnswerChanged {
		t.Fatal("an unchanged grant answer reached the updater as changed")
	}
	if !o.runOptions(release.Options{}, true).GrantAnswerChanged {
		t.Fatal("a changed grant answer did not reach the updater")
	}
}

func TestRunOptionsCarriesTimer(t *testing.T) {
	o := updateFlagsFor(t)
	if o.runOptions(release.Options{}, false).Timer {
		t.Fatal("a manual run reached the updater as a timer run")
	}
	*o.timer = true
	if !o.runOptions(release.Options{}, false).Timer {
		t.Fatal("--timer did not reach the updater")
	}
}

func TestRetryRefusesAVersionACheckAndATimer(t *testing.T) {
	cases := []struct {
		name string
		set  func(o *updateFlags)
		want string
	}{
		{"a named version", func(o *updateFlags) { *o.chart.version = "0.6.3" }, "--retry takes no --chart-version"},
		{"a check", func(o *updateFlags) { *o.check = true }, "it cannot be a --check"},
		{"a timer", func(o *updateFlags) { *o.timer = true }, "cannot be a --timer run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := updateFlagsFor(t)
			*o.retry = true
			c.set(o)
			err := retryRefusal(o)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("retryRefusal = %v, want a refusal naming %q", err, c.want)
			}
		})
	}
}

// --hold-box holds box's own replacement; --retry takes a chart release, so the two
// name different things and a run can do both.
func TestRetryCarriesTheBoxHoldWithoutRefusing(t *testing.T) {
	o := updateFlagsFor(t)
	*o.retry = true
	*o.holdBox = true
	if err := retryRefusal(o); err != nil {
		t.Fatalf("retryRefusal(--retry --hold-box) = %v, want it accepted", err)
	}
}

// The dashboard's record follows the same events the webhook is told: a step
// that stopped opens one condition, a step that moved clears it and every app
// it moved, and an app box put back opens its own.
func TestAnUpdateEventRecordsTheSameConditionForTheDashboard(t *testing.T) {
	at := time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)
	opts := notice.Options{Box: "box.example.com", Seedbox: "seedbox"}
	stopped := noticeFrom(opts, update.Notice{
		Event: update.EventStopped, Name: "s5n", From: "0.5.1", To: "0.5.2",
		Gate: "health", Error: "sonarr exited 3 times", On: "0.5.1",
	})
	updated := noticeFrom(opts, update.Notice{
		Event: update.EventUpdated, Name: "s5n", From: "0.5.1", To: "0.5.2",
		Apps: []update.AppChange{{App: "sonarr", From: "4.0.14", To: "4.0.15"}},
	})
	rolledBack := noticeFrom(opts, update.Notice{
		Event: update.EventRolledBack, Name: "s5n", From: "0.5.1", To: "0.5.2",
		Apps: []update.AppChange{{App: "radarr", From: "6.3", To: "6.4"}},
	})
	rec := &healthRecord{open: []attention.Notice{
		{ID: "rolled-back:sonarr", Event: "rolled-back", Text: "s5n: sonarr rolled back", Since: at},
		{ID: "rolled-back:radarr", Event: "rolled-back", Text: "s5n: radarr rolled back", Since: at},
	}}
	ctx := context.Background()

	if err := recordUpdate(ctx, attention.Recorder{Writer: rec}, update.Notice{Event: update.EventStopped, Name: "s5n"}, stopped, at); err != nil {
		t.Fatalf("recordUpdate: %v", err)
	}
	if len(rec.open) != 3 || !hasNotice(rec.open, "stopped") {
		t.Fatalf("a stopped step recorded %+v, want the stopped condition", rec.open)
	}
	for _, n := range rec.open {
		if n.ID != "stopped" {
			continue
		}
		if n.Event != notice.EventStopped || n.Text != stopped.Bare {
			t.Errorf("stopped = %+v, want the notice's own sentence %q", n, stopped.Bare)
		}
	}

	if err := recordUpdate(ctx, attention.Recorder{Writer: rec}, update.Notice{
		Event: update.EventUpdated, Name: "s5n", Apps: []update.AppChange{{App: "sonarr"}},
	}, updated, at); err != nil {
		t.Fatalf("recordUpdate: %v", err)
	}
	if hasNotice(rec.open, "stopped") || hasNotice(rec.open, "rolled-back:sonarr") {
		t.Errorf("a step that moved left %+v open", rec.open)
	}
	if !hasNotice(rec.open, "rolled-back:radarr") {
		t.Errorf("a step that moved closed another app's put-back: %+v", rec.open)
	}

	if err := recordUpdate(ctx, attention.Recorder{Writer: rec}, update.Notice{
		Event: update.EventRolledBack, Name: "s5n", Apps: []update.AppChange{{App: "radarr"}},
	}, rolledBack, at); err != nil {
		t.Fatalf("recordUpdate: %v", err)
	}
	if !hasNotice(rec.open, "rolled-back:radarr") {
		t.Fatalf("a put-back app recorded %+v, want its own condition", rec.open)
	}
	for _, n := range rec.open {
		if n.ID == "rolled-back:radarr" && (n.Event != notice.EventRolledBack || n.Text != rolledBack.Bare) {
			t.Errorf("rolled-back = %+v, want %q", n, rolledBack.Bare)
		}
	}
}

// hasNotice is one id in a record, for the assertions above.
func hasNotice(open []attention.Notice, id string) bool {
	for _, n := range open {
		if n.ID == id {
			return true
		}
	}
	return false
}
