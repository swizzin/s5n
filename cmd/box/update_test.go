package main

import (
	"flag"
	"strings"
	"testing"
)

// updateFlagsFor is addUpdateFlags over a fresh flag set, as runUpdate parses it.
func updateFlagsFor(t *testing.T) (*flag.FlagSet, *updateFlags) {
	t.Helper()
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	return fs, addUpdateFlags(fs)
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
			_, o := updateFlagsFor(t)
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
	_, o := updateFlagsFor(t)
	*o.retry = true
	*o.holdBox = true
	if err := retryRefusal(o); err != nil {
		t.Fatalf("retryRefusal(--retry --hold-box) = %v, want it accepted", err)
	}
}
