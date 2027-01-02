package seedbox

import (
	"context"
	"errors"
	"github.com/swizzin/s5n/internal/hostconf"
	"os"
	"path/filepath"
	"testing"
)

func TestMoveBackReloadsSystemdWhenTheUnitDidNotChange(t *testing.T) {
	f := newMoveFixture(t)
	unitDir := filepath.Join(f.base, "units")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	service, timer := hostconf.UnitFiles("/usr/local/bin/box", f.recordPath, f.newGrant, f.newValues)
	units := hostconf.DirUnits{Dir: unitDir}
	if _, err := units.Install(service, timer); err != nil {
		t.Fatal(err)
	}
	loaded := Files{Grant: f.newGrant, Values: f.newValues}
	reloadFails := true
	reloadsOK := 0
	unitFn := func(grant, values string) error {
		d := hostconf.DirUnits{Dir: unitDir, ReloadWith: func(context.Context) error {
			if reloadFails {
				return errors.New("systemctl daemon-reload failed")
			}
			reloadsOK++
			loaded = Files{Grant: grant, Values: values}
			return nil
		}}
		_, err := d.SetUpdatePaths(context.Background(), grant, values)
		return err
	}
	if res, err := f.move(); err != nil || !res.Moved {
		t.Fatalf("setup move = %+v, %v", res, err)
	}
	service, timer = hostconf.UnitFiles("/usr/local/bin/box", f.recordPath, f.newGrant, f.newValues)
	if _, err := units.Install(service, timer); err != nil {
		t.Fatal(err)
	}
	if _, err := MoveBack(unitFn); err == nil {
		t.Fatal("MoveBack succeeded with a failing daemon-reload")
	}
	if !f.exists(f.recordPath) {
		t.Fatal("MoveBack removed the record after a failing daemon-reload")
	}
	reloadFails = false
	res, err := MoveBack(unitFn)
	if err != nil || !res.Moved {
		t.Fatalf("retried MoveBack = %+v, %v", res, err)
	}
	if reloadsOK == 0 {
		t.Fatal("MoveBack did not reload systemd on the retry when the unit text was unchanged")
	}
	if f.exists(f.recordPath) {
		t.Fatal("record remained after rollback")
	}
	if loaded.Grant != f.oldGrant || loaded.Values != f.oldValues {
		t.Fatalf("systemd's loaded unit names %s and %s, want %s and %s", loaded.Grant, loaded.Values, f.oldGrant, f.oldValues)
	}
}
