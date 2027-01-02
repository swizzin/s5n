package main

import (
	"context"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveCallPassesTheUnitsValuesPathToMove(t *testing.T) {
	setEuid(t, 0)
	h := newMoveHarness(t)
	_ = os.Remove(h.oldVals)
	unitVals := filepath.Join(h.dir, "unit-values.yaml")
	h.writeUnit(h.oldGrant, unitVals)
	var got seedbox.MoveOptions
	moveSeedbox = func(opts seedbox.MoveOptions) (seedbox.MoveResult, error) {
		got = opts
		return seedbox.MoveResult{Reason: seedbox.ReasonGrantNotRoot}, nil
	}
	var buf strings.Builder
	if _, err := (moveCall{grantPath: h.oldGrant, valuesPath: h.oldVals, out: &say.Plain{W: &buf}}).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.UnitValues != unitVals {
		t.Fatalf("Move.UnitValues = %q, want the unit's %q", got.UnitValues, unitVals)
	}
}
