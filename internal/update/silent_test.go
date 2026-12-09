package update

import (
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/say"
)

// stepRecorder keeps every step a run starts, so a test can say what the screen
// says while one is running. The plain transcript writes nothing for a live-only
// line, so this is the seam that sees it.
type stepRecorder struct {
	say.Reporter
	started []string
}

func (r *stepRecorder) Start(op say.Op) say.Handle {
	r.started = append(r.started, op.StartLine())
	return r.Reporter.Start(op)
}

// The plan is the first thing an update prints, and the registry and cluster reads
// behind it are not instant: the screen says what it is reading rather than sitting
// under a phase header with nothing under it.
func TestThePlanSaysWhatItIsReading(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	rec := &stepRecorder{Reporter: h.u.Say}
	h.u.Say = rec

	if _, err := h.run(t, false); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(rec.started) == 0 {
		t.Fatalf("the run started no step before its plan:\n%s", h.out)
	}
	if got := rec.started[0]; !strings.Contains(got, "reading what this box runs") {
		t.Fatalf("the first step is %q, want the read the plan makes", got)
	}
	// It is a live line, not a transcript one: the documented screen still opens
	// with the plan's own heading.
	if first, _, _ := strings.Cut(h.out.String(), "\n"); !strings.HasPrefix(first, "s5n 0.4.0") {
		t.Fatalf("the transcript opens with %q, want the plan's heading", first)
	}
}
