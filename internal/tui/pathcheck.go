package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/swizzin/s5n/internal/setup"
)

// ShowPathCheck draws the path report: the columns table the transcript prints
// (setup.PathCheck.Text), with the two facts that carry meaning coloured. Rule 13
// is why it is a table and not a tree: the device, filesystem and room left are
// values a person compares down a column.
func (u *UI) ShowPathCheck(check setup.PathCheck) error {
	if u.themeErr != nil {
		return u.themeErr
	}
	u.begin()
	title := "  " + setup.PathTitle
	fmt.Fprintln(u.out, u.chrome.paint(title, accentStyle.Bold(true).Render(title)))
	rows := check.Rows()
	// The headings are one row of the same table: the widths come from the transcript's
	// own measurement, so the two never line up differently.
	w := setup.ColumnWidths(append([]setup.PathRow{setup.PathHeading}, rows...))
	u.pathRow(setup.PathHeading, nil, w, true)
	for i, row := range rows {
		u.pathRow(row, warnings(check.Reports[i]), w, false)
	}
	if check.Default != "" {
		line := "default " + check.Default
		if check.DefaultWhy != "" {
			line += ": " + check.DefaultWhy
		}
		width := u.width - 2
		if width < 20 {
			width = 20
		}
		for _, part := range wrapText(line, width) {
			fmt.Fprintf(u.out, "  %s\n", u.chrome.paint(part, mutedStyle.Render(part)))
		}
	}
	u.end()
	return nil
}

// pathRow is one path's line: the columns Text prints, wrapped where the terminal
// runs out, then the notes under the kind column. A heading is drawn muted and whole.
func (u *UI) pathRow(row setup.PathRow, warns []string, w [5]int, muted bool) {
	cols := []string{
		fmt.Sprintf("%-*s", w[0], row.Kind),
		fmt.Sprintf("%-*s", w[1], row.Path),
		fmt.Sprintf("%-*s", w[2], row.State),
		fmt.Sprintf("%-*s", w[3], row.Device),
		fmt.Sprintf("%-*s", w[4], row.FSType),
		row.Free,
	}
	if muted {
		line := "  " + strings.Join(cols, "  ")
		fmt.Fprintln(u.out, u.chrome.paint(line, mutedStyle.Render(line)))
		return
	}
	head := "  " + cols[0] + "  " + cols[1] + "  "
	rest := strings.Join(cols[2:], "  ")
	cont := strings.Repeat(" ", lipgloss.Width(head))
	for i, line := range wrapText(rest, u.width-lipgloss.Width(head)) {
		if i == 0 {
			fmt.Fprintf(u.out, "%s%s\n", head, u.chrome.paint(line, inkStyle.Render(line)))
			continue
		}
		fmt.Fprintf(u.out, "%s%s\n", cont, u.chrome.paint(line, inkStyle.Render(line)))
	}
	noteIndent := "  " + strings.Repeat(" ", w[0]) + "  "
	for _, clamp := range warns {
		for i, line := range wrapText("⚠ "+clamp, u.width-lipgloss.Width(noteIndent)-2) {
			if i == 0 {
				fmt.Fprintf(u.out, "%s%s\n", noteIndent, u.chrome.paint(line, badStyle.Render(line)))
				continue
			}
			fmt.Fprintf(u.out, "%s  %s\n", noteIndent, u.chrome.paint(line, badStyle.Render(line)))
		}
	}
	for _, note := range row.Notes {
		// A `!` note is the warning drawn with ⚠ above it: one fact, one line.
		if strings.HasPrefix(note, "!") {
			continue
		}
		for _, line := range wrapText(note, u.width-lipgloss.Width(noteIndent)) {
			fmt.Fprintf(u.out, "%s%s\n", noteIndent, u.chrome.paint(line, mutedStyle.Render(line)))
		}
	}
}

// warnings are the red lines under a path's row: the two ways a path can sink the
// host, both about the disk rather than the directory. Only a missing path is
// warned about, since an existing one has whatever the operator gave it, and the
// same-device case is this renderer's alone.
func warnings(r setup.PathReport) []string {
	if r.Exists {
		return nil
	}
	if r.OnRoot {
		return []string{"mount point is / — writing here grows the system disk"}
	}
	if r.SameDevice {
		return []string{"shares the root device (" + r.Device() + ") — filling it takes the host down"}
	}
	return nil
}
