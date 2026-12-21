package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/migrate/apply"
	"github.com/swizzin/s5n/internal/migrate/bundle"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/seedbox"
)

func TestAttachRollbackRunningRefusesUnreadableRecord(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "record.json")
	if err := os.WriteFile(bad, []byte("not: [valid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := &migrateApplyFlags{install: &installFlags{record: &bad}}
	env := apply.Env{}
	if err := attachRollbackRunning(o, &seedbox.Seedbox{}, &env); err == nil {
		t.Fatal("attachRollbackRunning swallowed an unreadable cluster record")
	}
}

func TestSurveyEnvCarriesPlanOwnerIDs(t *testing.T) {
	chart := chartWithVariants(t)
	cat, err := catalog.Parse(chart.Ref+"/"+catalog.FileName, chart.Catalog, chart.Values, chart.Schema)
	if err != nil {
		t.Fatalf("parse catalog: %v", err)
	}
	values, err := seedbox.Pending(seedbox.Chart{Values: chart.Values, Schema: chart.Schema}, "")
	if err != nil {
		t.Fatalf("pending values: %v", err)
	}
	p := &plan.Plan{
		Version: plan.Version,
		Source:  &plan.Source{Owner: &plan.Owner{UID: 1001, GID: 1002}},
		Data:    []plan.Data{{Root: "/home/s5n/alice/data"}},
		Apps:    map[string]plan.App{},
	}
	env, err := surveyEnv(p, &bundle.Opened{Dir: t.TempDir()}, cat, chart, values, false, t.TempDir())
	if err != nil {
		t.Fatalf("surveyEnv: %v", err)
	}
	if env.PUID != 1001 || env.PGID != 1002 {
		t.Fatalf("surveyEnv PUID:PGID = %d:%d, want 1001:1002", env.PUID, env.PGID)
	}
}
