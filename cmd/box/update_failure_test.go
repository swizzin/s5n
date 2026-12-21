package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/update"
)

func TestAFailedStepSaysWhyUnderItsRow(t *testing.T) {
	var buf bytes.Buffer
	out := &say.Plain{W: &buf, Err: &buf}
	cause := errors.New("update s5n to 0.6.4: radarr cannot be snapshotted: no space left for a copy")
	res := update.Result{Target: "0.6.4"}

	err := reportUpdateFailure(out, res, cause)
	if !say.ReportedBy(err) {
		t.Fatalf("the error is not marked as drawn, so the command would print it a second time")
	}
	got := buf.String()
	if !strings.Contains(strings.Join(strings.Fields(got), " "), "radarr cannot be snapshotted: no space left for a copy") {
		t.Fatalf("the reason is not on screen:\n%s", got)
	}
	if strings.Contains(got, "✗") {
		t.Fatalf("the reason drew a second ✗; the step's row is the one:\n%s", got)
	}
}

// An undeployed release stops update at its plan, and the refusal keeps the
// command that clears it instead of flattening it to a sentence.
func TestAnUpdatePlanFailureKeepsTheRefusalCommand(t *testing.T) {
	var buf bytes.Buffer
	out := &say.Plain{W: &buf, Err: &buf}
	refusal := say.Subject{
		Name:    release.ReleaseName,
		Facts:   []string{"revision 1", "failed"},
		Why:     "there is no earlier revision to roll back to",
		Command: "helm uninstall s5n -n testbox && box apply",
		Err:     errors.New("a release named s5n exists in testbox but is not deployed (status \"failed\"); there is no earlier revision to roll back to"),
	}
	err := reportUpdateFailure(out, update.Result{}, refusal)
	if !say.ReportedBy(err) {
		t.Fatalf("the refusal is not marked as drawn")
	}
	for _, want := range []string{"✗ s5n", "revision 1 · failed", "helm uninstall s5n -n testbox && box apply"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the refusal row is missing %q:\n%s", want, buf.String())
		}
	}
}

func TestAnUpdateThatPlannedNothingNamesTheChart(t *testing.T) {
	var buf bytes.Buffer
	out := &say.Plain{W: &buf, Err: &buf}
	err := reportUpdateFailure(out, update.Result{}, errors.New("read oci://example/charts/s5n: unauthorized"))
	if !say.ReportedBy(err) {
		t.Fatalf("the error is not marked as drawn")
	}
	if got := buf.String(); !strings.Contains(got, "✗ chart") || !strings.Contains(got, "unauthorized") {
		t.Fatalf("the chart row does not carry the reason:\n%s", got)
	}
}
