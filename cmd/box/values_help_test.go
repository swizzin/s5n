package main

import (
	"flag"
	"testing"
)

func TestValuesHelpDoesNotNameOneHostsDefault(t *testing.T) {
	fs := flag.NewFlagSet("configure", flag.ContinueOnError)
	addInitFlags(fs, chartVersionApplies)
	const want = "your values file (default: the seedbox's own)"
	if got := fs.Lookup("values").Usage; got != want {
		t.Fatalf("--values help = %q, want %q", got, want)
	}
}
