package apply

// report.go is a run's own account: what it moves, renames, keeps and leaves, as
// the page a person reads in full (docs/output.md, rule 7). It is the other half of
// the read's report: folded confirm rows, counted rewrites, notes once each, values
// left, and workloads staying behind.

import (
	"strconv"
	"time"

	"github.com/swizzin/s5n/internal/migrate/report"
	"github.com/swizzin/s5n/internal/say"
)

// Report is this run's report. It is written beside the snapshot before the one
// question, so the page a person is shown is the page they can read afterwards.
func (s Summary) Report(kind, snapshot string, taken time.Time, box string) report.Doc {
	d := report.Doc{Kind: kind, Snapshot: snapshot, Taken: taken, Box: box}
	d.Counts = s.reportCounts()
	for _, sec := range []report.Section{
		{Title: titleApps, Rows: s.reportApps()},
		{Title: titleLibrary, Rows: s.reportLibrary()},
		{Title: "needs you", Rows: tableRows(s.needsYou())},
		{Title: "left as they are", Rows: s.reportLeft()},
		{Title: "notes", Rows: tableRows(s.goodToKnow())},
		{Title: "not migrated", Rows: tableRows(s.notMigrated())},
		{Title: "decisions", Rows: s.reportDefaults()},
	} {
		if len(sec.Rows) > 0 {
			d.Sections = append(d.Sections, sec)
		}
	}
	return d
}

// reportCounts is the summary at the top: the numbers a person takes in before
// deciding whether to read the rest.
func (s Summary) reportCounts() []report.Count {
	var bytes int64
	for _, in := range s.Instances {
		bytes += in.Staged.Bytes
	}
	kept := 0
	for _, in := range s.Instances {
		kept += len(in.Keys) + len(in.Owned)
		if in.Token != "" {
			kept++
		}
	}
	counts := []report.Count{
		{Label: "apps", Value: strconv.Itoa(len(s.Instances))},
		{Label: "carried", Value: bytesText(bytes)},
	}
	if n := len(s.Renames) + len(s.MediaRenames) + len(s.HomeRenames) + len(s.HomeMoves); n > 0 {
		counts = append(counts, report.Count{Label: "renamed", Value: counted(n, "directory", "directories")})
	}
	if kept > 0 {
		counts = append(counts, report.Count{Label: "kept", Value: counted(kept, "credential", "credentials")})
	}
	if n := s.leftCount(); n > 0 {
		counts = append(counts, report.Count{Label: "left as they are", Value: counted(n, "value", "values")})
	}
	if n := s.noteCount(); n > 0 {
		counts = append(counts, report.Count{Label: "notes", Value: strconv.Itoa(n)})
	}
	if n := len(s.Outside); n > 0 {
		counts = append(counts, report.Count{Label: "not migrated", Value: counted(n, "workload", "workloads")})
	}
	return counts
}

// reportApps is one row per planned app with every fact the run knows about it:
// the size, what it carries, what changes, what is kept and what was stopped.
func (s Summary) reportApps() []report.Row {
	rows := make([]report.Row, 0, len(s.Instances))
	for _, in := range s.Instances {
		rows = append(rows, report.Row{Name: in.App, Facts: appFacts(in)})
	}
	return rows
}

// reportLibrary is each adopted root and what the run renames under the data root.
func (s Summary) reportLibrary() []report.Row {
	var rows []report.Row
	for _, root := range s.Roots {
		rows = append(rows, report.Row{Name: dataRootLabel(root), Facts: dataRootFacts(root)})
	}
	if facts := renameFacts(s.Renames, s.Rehearsal); facts != "" {
		rows = append(rows, report.Row{Name: "data", Facts: []string{facts}})
	}
	if facts := renameFacts(s.MediaRenames, s.Rehearsal); facts != "" {
		rows = append(rows, report.Row{Name: titleLibrary, Facts: []string{facts}})
	}
	if facts := renameFacts(s.HomeRenames, s.Rehearsal); facts != "" {
		row := report.Row{Name: titleFolders, Facts: []string{facts}}
		if !s.Rehearsal {
			// The state the folder is left in: moved there by one rename.
			row.Facts = append(row.Facts, "renamed")
		}
		rows = append(rows, row)
	}
	if facts := renameFacts(s.HomeMoves, s.Rehearsal); facts != "" {
		row := report.Row{Name: titleHome, Facts: []string{facts}}
		if !s.Rehearsal {
			row.Facts = append(row.Facts, "renamed")
		}
		rows = append(rows, row)
	}
	if s.HomeLink != "" {
		fact := arrow(s.HomeLink)
		if s.Rehearsal {
			fact = "the real run links " + fact
		}
		rows = append(rows, report.Row{Name: titleLink, Facts: []string{fact}})
	}
	if len(s.Repoints) > 0 {
		facts := make([]string, 0, len(s.Repoints))
		for _, r := range s.Repoints {
			facts = append(facts, arrow(r))
		}
		rows = append(rows, report.Row{Name: titleRepoint, Facts: facts})
	}
	return rows
}

// reportLeft is every value left as it is: the screen's clause and the rewriter's
// whole sentence (rules 2 and 7).
func (s Summary) reportLeft() []report.Row {
	var rows []report.Row
	for _, in := range s.Instances {
		for _, l := range in.Left {
			facts := []string{stateKept, l.Why}
			if l.Detail != "" {
				facts = append(facts, l.Detail)
			}
			rows = append(rows, report.Row{Name: in.App + " " + l.What, Facts: facts})
		}
	}
	return rows
}

// reportDefaults is the plan's own decisions with their reasons.
func (s Summary) reportDefaults() []report.Row {
	rows := make([]report.Row, 0, len(s.Defaults))
	for _, d := range s.Defaults {
		rows = append(rows, report.Row{Facts: []string{d}})
	}
	return rows
}

// tableRows is a grouped block's rows as report rows.
func tableRows(rows []say.TableRow) []report.Row {
	out := make([]report.Row, 0, len(rows))
	for _, r := range rows {
		out = append(out, report.Row{Name: r.Name, Facts: r.Facts})
	}
	return out
}
