package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
)

// cardWidth is the frame around the closing card: fixed rather than the terminal's
// width, so a 100- and an 80-column terminal draw the same card, and it fits the
// narrowest terminal box supports.
const cardWidth = 66

// chrome is box's own furniture around huh: the header line and the step counter,
// kept apart from the forms so the copy and the frame are one place and the
// NO_COLOR drawing is the same code with the colours dropped.
type chrome struct {
	noColor     bool
	step, total int
	question    string
	// phase is the section name in the header; empty is "seedbox setup".
	phase string
	// width is the terminal's columns; zero is the narrowest box supports.
	width int
	// answers are the text answers given so far. A secret never goes here: the
	// breadcrumb is shown on screen.
	answers []answered
	// last is the step already printed, so a step with several fields (the two
	// paths, then the confirm) gets one masthead.
	last string
	// opened is a section whose header is already drawn: a confirm inside it asks
	// its question without printing the section again. A step clears it, since a
	// question of the flow carries its own masthead.
	opened bool
}

// pending is the header to print for this step, or false when it is already on screen.
func (c *chrome) pending() (string, bool) {
	if c.opened {
		return "", false
	}
	key := fmt.Sprintf("%d/%d\x00%s\x00%s", c.step, c.total, c.phase, c.question)
	if key == c.last {
		return "", false
	}
	c.last = key
	return c.masthead(), true
}

// answered is one text answer and its step. The breadcrumb shows only earlier
// steps, so a step's own answers appear once it is done.
type answered struct {
	step  int
	value string
}

// remember records a text answer for the breadcrumb.
func (c *chrome) remember(value string) {
	if strings.TrimSpace(value) == "" {
		return
	}
	c.answers = append(c.answers, answered{step: c.step, value: value})
}

// paint applies a style unless NO_COLOR asked for none.
func (c *chrome) paint(plain, styled string) string {
	if c.noColor {
		return plain
	}
	return styled
}

// room is how many columns the header has to work with: the terminal's, or the
// narrowest box supports when nobody measured it.
func (c *chrome) room() int {
	if c.width > 0 {
		return c.width
	}
	return defaultWidth
}

// trail is the answers-so-far line, or "". It gives up as little as possible: a
// path loses its middle first (/srv/…/data still says which tree and directory),
// and only then are whole answers dropped, keeping the pinned domain and the
// newest answer, nearest the question on screen.
func (c *chrome) trail(max int) string {
	var values []string
	for _, a := range c.answers {
		if a.step >= c.step {
			continue
		}
		values = append(values, a.value)
	}
	if len(values) == 0 {
		return ""
	}
	if trailFits(values, max) {
		return strings.Join(values, " · ")
	}
	elided := make([]string, len(values))
	for i, v := range values {
		elided[i] = elidePath(v)
	}
	values = elided
	if trailFits(values, max) {
		return strings.Join(values, " · ")
	}

	// Dropping is now unavoidable. The first answer is the domain: an elided path
	// is still recognisable, an elided domain is "…", so it is pinned and only the
	// answers between it and the newest are dropped.
	if lipgloss.Width("→ "+values[0]) > max {
		return trimTrail(values, max)
	}
	parts := []string{values[0]}
	for i := len(values) - 1; i >= 1; i-- {
		candidate := append([]string{parts[0]}, append([]string{values[i]}, parts[1:]...)...)
		if !trailFits(candidate, max) {
			break
		}
		parts = candidate
	}
	if len(parts) == 1 {
		trail := parts[0] + " · …"
		if !c.fits(trail, max) {
			trail = parts[0]
		}
		return trail
	}
	trail := parts[0] + " · … · " + strings.Join(parts[1:], " · ")
	if !c.fits(trail, max) {
		// The marker is wider than what the answers leave; they still say it.
		trail = strings.Join(parts, " · ")
	}
	return trail
}

// trailFits says whether a trail of these answers fits in max columns.
func trailFits(values []string, max int) bool {
	return lipgloss.Width("→ "+strings.Join(values, " · ")) <= max
}

// fits applies trailFits to one rendered trail.
func (c *chrome) fits(trail string, max int) bool {
	return lipgloss.Width("→ "+trail) <= max
}

// trimTrail is the last resort, for a domain too wide to keep: the newest answers,
// the oldest dropped, and a marker when something was.
func trimTrail(values []string, max int) string {
	var parts []string
	dropped := false
	for i := len(values) - 1; i >= 0; i-- {
		candidate := strings.Join(append([]string{values[i]}, parts...), " · ")
		if lipgloss.Width("→ "+candidate) > max {
			dropped = true
			break
		}
		parts = append([]string{values[i]}, parts...)
	}
	trail := strings.Join(parts, " · ")
	if dropped && trail != "" && lipgloss.Width("→ … · "+trail) <= max {
		trail = "… · " + trail
	}
	return trail
}

// elidePath shortens an absolute path to its first and last segment: /srv/s5n/data
// becomes /srv/…/data. Anything without a middle segment to spare is unchanged.
func elidePath(v string) string {
	if !strings.HasPrefix(v, "/") {
		return v
	}
	parts := strings.Split(v, "/")
	// "/srv/s5n/data" splits into ["", "srv", "s5n", "data"]: the empty head is the
	// leading slash, so four parts are the shortest path with a middle.
	if len(parts) < 4 || parts[len(parts)-1] == "" {
		return v
	}
	return "/" + parts[1] + "/…/" + parts[len(parts)-1]
}

// header is one line, no frame: box's name and the section this question belongs to.
// The step counter is not drawn: the flow's total is only known once the apps answer,
// so an n/m would change mid-run, and the section and the question already say where
// the person is (docs/output.md rule 9).
func (c *chrome) header(section string) string {
	line := clip("box · s5n · "+section, c.room())
	return c.paint(line, accentStyle.Bold(true).Render(line))
}

// section is what this run calls the part it is in: the phase the reporter named, or
// the setup questions' own name.
func (c *chrome) section() string {
	if c.phase != "" {
		return c.phase
	}
	return "seedbox setup"
}

// masthead is the chrome above every field: the header line, the step's question and,
// once answered, the answers so far, so the operator sees where they are without
// scrolling back.
func (c *chrome) masthead() string {
	lines := []string{c.header(c.section())}
	inner := c.room() - 4
	if c.question != "" {
		q := clip(c.question, inner)
		lines = append(lines, "  "+c.paint(q, boldInkStyle.Render(q)))
	}
	if trail := c.trail(inner); trail != "" {
		t := "→ " + trail
		lines = append(lines, "  "+c.paint(t, mutedStyle.Render(t)))
	}
	return strings.Join(lines, "\n")
}

// phaseHead is the header line alone: a section has no question and no step counter.
func (c *chrome) phaseHead(name string) string {
	return c.header(name)
}

// clip shortens a line to max columns with an ellipsis: a header or an answer somebody
// typed must never run past the terminal it is drawn on.
func clip(s string, max int) string {
	if lipgloss.Width(s) <= max {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r)+"…") > max {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}
