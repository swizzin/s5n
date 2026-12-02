package main

// update_receipt_test.go is the update's wiring receipt: one row, drawn by the run.

import (
	"testing"

	"github.com/swizzin/s5n/internal/say"
)

// The update's applier leaves the receipt to the run: update draws the row once,
// under the step it belongs to, and the apply keeps it in its result.
func TestTheUpdatesApplierLeavesTheReceiptToTheRun(t *testing.T) {
	app := applierFor(nil, &say.Plain{}, "", false)
	if !app.ReceiptByCaller {
		t.Error("the update's applier would draw the wiring receipt itself, and so would update")
	}
}
