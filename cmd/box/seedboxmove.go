package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
)

var (
	moveSeedbox        = seedbox.Move
	moveSeedboxBack    = seedbox.MoveBack
	moveUnits          = func() hostconf.Units { return hostconf.Systemd() }
	moveGrantDir       = seedbox.GrantDir
	moveOwnerOldValues = seedbox.OwnerOldValues
)

const (
	moveSettings = "settings"
	moveGrant    = "grant"
	moveNotMoved = "not moved"
)

func lstatPresent(path string) bool {
	if path == "" {
		return false
	}
	_, err := os.Lstat(path)
	return err == nil || !errors.Is(err, fs.ErrNotExist)
}

type moveCandidate struct {
	raw string
	eff string
}

type moveCall struct {
	grantPath  string
	valuesPath string
	typed      bool
	timer      bool
	out        say.Reporter
}

func (c moveCall) report() say.Reporter { return say.Or(c.out, nil) }

//nolint:gocognit // the candidate, error and row order of the move
func (c moveCall) run(ctx context.Context) (seedbox.Files, error) {
	orig := seedbox.Files{Grant: c.grantPath, Values: c.valuesPath}
	if geteuid() != 0 {
		return orig, nil
	}
	oldRoot := filepath.Join(moveGrantDir, "root.yaml")
	if !lstatPresent(oldRoot) {
		return c.finishMoved(ctx, orig)
	}
	if filepath.Clean(c.grantPath) != filepath.Clean(oldRoot) {
		return orig, nil
	}
	units := moveUnits()
	var rawCandidates []string
	addRaw := func(path string) {
		if path == "" {
			return
		}
		for _, prev := range rawCandidates {
			if seedbox.SameFile(prev, path) {
				return
			}
		}
		rawCandidates = append(rawCandidates, path)
	}
	addRaw(c.valuesPath)
	_, unitValuesRaw, unitOK, err := units.ReadUpdatePaths()
	if err != nil {
		return orig, err
	}
	if unitOK {
		addRaw(unitValuesRaw)
	}
	addRaw(moveOwnerOldValues(c.grantPath))
	var candidates []moveCandidate
	for _, raw := range rawCandidates {
		eff := seedbox.TranslatePath(raw)
		duplicate := false
		for _, prev := range candidates {
			if seedbox.SameFile(prev.eff, eff) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		candidates = append(candidates, moveCandidate{raw: raw, eff: eff})
	}
	var present []moveCandidate
	for _, cand := range candidates {
		if lstatPresent(cand.eff) {
			present = append(present, cand)
		}
	}
	chosen := candidates[0]
	switch {
	case len(present) == 1:
		chosen = present[0]
	case len(present) > 1 && !c.timer && c.typed:
		for _, cand := range candidates {
			if filepath.Clean(cand.raw) == filepath.Clean(c.valuesPath) || filepath.Clean(cand.eff) == filepath.Clean(seedbox.TranslatePath(c.valuesPath)) {
				chosen = cand
				break
			}
		}
	case len(present) > 1 && c.timer:
		return orig, nil
	case len(present) > 1:
		names := make([]string, 0, len(present))
		for _, cand := range present {
			names = append(names, cand.eff)
		}
		return orig, fmt.Errorf("two settings files found: %s. Pass the right one with --values", say.And(names))
	}
	var others []string
	for _, cand := range candidates {
		if filepath.Clean(cand.raw) == filepath.Clean(chosen.raw) {
			continue
		}
		others = append(others, cand.raw)
	}
	unit := unitWriter(ctx, units)
	unitValues := ""
	if unitOK {
		unitValues = unitValuesRaw
	}
	res, err := moveSeedbox(seedbox.MoveOptions{
		GrantPath:   c.grantPath,
		ValuesPath:  chosen.eff,
		UnitValues:  unitValues,
		OtherValues: others,
		Unit:        unit,
	})
	if err != nil {
		if c.timer && rootGrantIsOnlyGrant() {
			c.report().Warn(err.Error())
			return orig, nil
		}
		return orig, err
	}
	if res.Reason != "" {
		if row, ok := reasonRow(res); ok {
			c.report().Rows([]say.Row{row})
		}
		return orig, nil
	}
	files := res.Files
	if lstatPresent(files.Values) {
		c.report().Rows([]say.Row{{Mark: say.MarkDone, Name: moveSettings, Facts: []string{"moved to " + files.Values}}})
	} else {
		c.report().Rows([]say.Row{{Mark: say.MarkDone, Name: moveGrant, Facts: []string{"moved to " + files.Grant}}})
	}
	if rows := c.ignoredRows(rawCandidates, files); len(rows) > 0 {
		c.report().Rows(rows)
	}
	return files, nil
}

func unitWriter(ctx context.Context, units hostconf.Units) func(grant, values string) error {
	return func(grant, values string) error {
		oldGrant, oldValues, ok, err := units.ReadUpdatePaths()
		if err != nil {
			return err
		}
		if ok && filepath.Clean(oldGrant) == filepath.Clean(grant) && filepath.Clean(oldValues) == filepath.Clean(values) {
			return nil
		}
		_, err = units.SetUpdatePaths(ctx, grant, values)
		return err
	}
}

func (c moveCall) finishMoved(ctx context.Context, orig seedbox.Files) (seedbox.Files, error) {
	units := moveUnits()
	unit := unitWriter(ctx, units)
	res, err := moveSeedbox(seedbox.MoveOptions{GrantPath: c.grantPath, ValuesPath: c.valuesPath, Unit: unit})
	if err != nil {
		if c.timer && rootGrantIsOnlyGrant() {
			c.report().Warn(err.Error())
			return orig, nil
		}
		return orig, err
	}
	if res.Reason != "" || !res.Moved {
		return orig, nil
	}
	var rawCandidates []string
	if c.valuesPath != "" {
		rawCandidates = append(rawCandidates, c.valuesPath)
	}
	if old := moveOwnerOldValues(c.grantPath); old != "" {
		rawCandidates = append(rawCandidates, old)
	}
	if rows := c.ignoredRows(rawCandidates, res.Files); len(rows) > 0 {
		c.report().Rows(rows)
	}
	return res.Files, nil
}

func (c moveCall) ignoredRows(rawCandidates []string, files seedbox.Files) []say.Row {
	var rows []say.Row
	var seenIgnored []string
	for _, raw := range rawCandidates {
		if seedbox.SameFile(raw, files.Values) || seedbox.SameFile(raw, files.Grant) {
			continue
		}
		duplicate := false
		for _, prev := range seenIgnored {
			if seedbox.SameFile(prev, raw) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		if lstatPresent(raw) {
			seenIgnored = append(seenIgnored, raw)
			rows = append(rows, say.Row{Mark: say.MarkNote, Name: moveSettings, Facts: []string{raw + " is ignored", fmt.Sprintf("box reads %s", files.Values)}})
		}
	}
	return rows
}

func rootGrantIsOnlyGrant() bool {
	root := filepath.Join(moveGrantDir, "root.yaml")
	if !lstatPresent(root) {
		return false
	}
	entries, err := os.ReadDir(moveGrantDir)
	if err != nil {
		return false
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			n++
		}
	}
	return n == 1
}

func reasonRow(res seedbox.MoveResult) (say.Row, bool) {
	switch res.Reason {
	case seedbox.ReasonGrantNotRoot:
		return say.Row{}, false
	case seedbox.ReasonNoLogin:
		if res.LoginRoot {
			return say.Row{Mark: say.MarkNote, Name: moveSettings, Facts: []string{moveNotMoved, "the login is root"}}, true
		}
		return say.Row{Mark: say.MarkNote, Name: moveSettings, Facts: []string{moveNotMoved, "the grant has no login"}}, true
	case seedbox.ReasonNoPUID:
		return say.Row{Mark: say.MarkNote, Name: moveSettings, Facts: []string{moveNotMoved, "the grant has no puid"}}, true
	case seedbox.ReasonHomeUnwritable:
		return say.Row{Mark: say.MarkNote, Name: moveSettings, Facts: []string{moveNotMoved, fmt.Sprintf("uid %d can't write to %s", res.UID, res.Folder)}}, true
	case seedbox.ReasonSettingsUnreadable:
		row := say.Row{Mark: say.MarkNote, Name: moveSettings, Facts: []string{moveNotMoved, fmt.Sprintf("uid %d can't change %s", res.UID, res.Folder)}}
		if res.FolderInHome && res.Folder != "" {
			row.Command = fmt.Sprintf("sudo chown -R %d:%d %s", res.UID, res.GID, res.Folder)
		}
		return row, true
	case seedbox.ReasonNewPathTaken:
		return say.Row{Mark: say.MarkNote, Name: moveSettings, Facts: []string{moveNotMoved, res.Path + " already exists"}}, true
	case seedbox.ReasonFolderShared:
		return say.Row{Mark: say.MarkNote, Name: moveSettings, Facts: []string{moveNotMoved, "others can write to " + res.Folder}}, true
	}
	return say.Row{}, false
}

func updateMove(o *updateFlags, out say.Reporter) func(context.Context) error {
	return func(ctx context.Context) error {
		if *o.check || *o.rollbackBox {
			return nil
		}
		files, err := moveCall{
			grantPath:  *o.grantPath,
			valuesPath: *o.valuesPath,
			typed:      o.given("values"),
			timer:      *o.timer,
			out:        out,
		}.run(ctx)
		if err != nil {
			return err
		}
		*o.grantPath = files.Grant
		*o.valuesPath = files.Values
		return nil
	}
}

func moveNewInstall(ctx context.Context, o *initFlags, out say.Reporter) error {
	files, err := moveCall{
		grantPath:  *o.grantPath,
		valuesPath: *o.valuesPath,
		typed:      o.given("values"),
		out:        out,
	}.run(ctx)
	if err != nil {
		return err
	}
	*o.grantPath = files.Grant
	*o.valuesPath = files.Values
	return nil
}
