package tui

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestDecide(t *testing.T) {
	for _, tc := range []struct {
		name string
		term Terminal
		want Plan
	}{
		{"a normal terminal gets huh", Terminal{Stdin: true, Stdout: true, TERM: "xterm-256color"}, Plan{Mode: ModeHuh}},
		{"NO_COLOR keeps huh and drops colour", Terminal{Stdin: true, Stdout: true, TERM: "xterm", NoColor: true}, Plan{Mode: ModeHuh, NoColor: true}},
		{"TERM=dumb is the line prompt", Terminal{Stdin: true, Stdout: true, TERM: "dumb"}, Plan{Mode: ModePlain}},
		{"no terminal on stdin is the line prompt", Terminal{Stdout: true, TERM: "xterm"}, Plan{Mode: ModePlain}},
		{"no terminal on stdout is the line prompt", Terminal{Stdin: true, TERM: "xterm"}, Plan{Mode: ModePlain}},
		{"--plain wins over a good terminal", Terminal{Stdin: true, Stdout: true, TERM: "xterm", Plain: true}, Plan{Mode: ModePlain}},
		{"--plain and NO_COLOR is still the line prompt", Terminal{Stdin: true, Stdout: true, TERM: "xterm", Plain: true, NoColor: true}, Plan{Mode: ModePlain}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decide(tc.term); got != tc.want {
				t.Fatalf("Decide(%+v) = %+v, want %+v", tc.term, got, tc.want)
			}
		})
	}
}

func TestThemePaintsAndDropsColour(t *testing.T) {
	styled := huhTheme(false)
	if got := styled.Focused.Title.GetForeground(); got == nil {
		t.Fatal("the themed title has no colour")
	}
	if out := styled.Focused.Title.Render("domain"); !strings.Contains(out, "\x1b[") {
		t.Fatalf("the themed title renders no escapes: %q", out)
	}
	if got := styled.Focused.FocusedButton.GetBackground(); got == nil {
		t.Fatal("the focused button has no background: the selected choice must be visible")
	}

	plain := huhTheme(true)
	if out := plain.Focused.Title.Render("domain"); out != "domain" {
		t.Fatalf("the plain theme still styles text: %q", out)
	}
	if out := plain.Focused.FocusedButton.Render("yes"); strings.Contains(out, "\x1b[38;") || strings.Contains(out, "\x1b[48;") {
		t.Fatalf("the plain theme still emits colour: %q", out)
	}
}

// A step's header is one line, box · s5n · <section>, with no frame and no width of
// its own: it fits the terminal at any width, and NO_COLOR draws the same text
// without colour.
func TestAStepHeaderIsOnePlainLine(t *testing.T) {
	for _, width := range []int{40, 66, 80, 120} {
		c := &chrome{width: width, noColor: true}
		lines := strings.Split(c.phaseHead("platform"), "\n")
		if len(lines) != 1 {
			t.Fatalf("width %d: the header is %d lines, want one:\n%s", width, len(lines), c.phaseHead("platform"))
		}
		if got := lines[0]; got != "box · s5n · platform" {
			t.Fatalf("width %d: the header is %q, want box · s5n · platform", width, got)
		}
		if w := lipgloss.Width(lines[0]); w > width {
			t.Fatalf("width %d: the header is %d columns wide", width, w)
		}
	}

	// A question's header is the same line, with the step it belongs to.
	c := &chrome{width: 80, step: 2, total: 4, question: "where should your data live?"}
	shown := strings.Split(stripANSI(c.masthead()), "\n")
	if got, want := shown[0], "box · s5n · seedbox setup · 2/4"; got != want {
		t.Fatalf("the question's header = %q, want %q", got, want)
	}
	if strings.Contains(strings.Join(shown, "\n"), "╭") {
		t.Fatalf("the header is still framed:\n%s", strings.Join(shown, "\n"))
	}

	// The accent colour, unless NO_COLOR asked for none.
	c.noColor = false
	if got := c.phaseHead("platform"); !strings.Contains(got, colourOf(accentStyle)) {
		t.Fatalf("the header is not in the accent colour: %q", got)
	}
}

func TestMastheadTrimsALongBreadcrumb(t *testing.T) {
	c := &chrome{width: 80, step: 3, total: 4, question: "which apps should run here?"}
	c.answers = []answered{
		{step: 1, value: "box.example.com"},
		{step: 2, value: "/srv/a/very/long/seedbox/data/path/that/keeps/going"},
		{step: 2, value: "/srv/a/very/long/seedbox/config/path/that/keeps/going"},
	}
	shown := stripANSI(c.masthead())
	for i, line := range strings.Split(shown, "\n") {
		if got := lipgloss.Width(line); got > c.room() {
			t.Fatalf("line %d is %d wide, want at most %d: %q", i, got, c.room(), line)
		}
	}
	// Deep paths are shortened rather than pushing the domain out; the elision is
	// the visible sign the line was trimmed.
	if !strings.Contains(shown, "…") {
		t.Fatalf("nothing says the breadcrumb was trimmed:\n%s", shown)
	}
}

// Two paths fill the line, so the breadcrumb elides them rather than the domain: a
// path's middle is what can go.
func TestMastheadElidesPathsBeforeDroppingItems(t *testing.T) {
	c := &chrome{width: 64, step: 3, total: 4, question: "which apps should run here?"}
	c.answers = []answered{
		{step: 1, value: "box.example.com"},
		{step: 2, value: "/tmp/s5n-demo/data"},
		{step: 2, value: "/tmp/s5n-demo/config"},
	}
	for i, line := range strings.Split(stripANSI(c.masthead()), "\n") {
		if got := lipgloss.Width(line); got > c.room() {
			t.Fatalf("line %d is %d wide, want at most %d: %q", i, got, c.room(), line)
		}
	}
	trail := c.trail(c.room() - 4)
	for _, want := range []string{"box.example.com", "/tmp/…/data", "/tmp/…/config"} {
		if !strings.Contains(trail, want) {
			t.Fatalf("the trail is missing %q: %s", want, trail)
		}
	}
	if strings.Contains(trail, "· … ·") || strings.HasPrefix(trail, "…") {
		t.Fatalf("an answer was dropped when eliding the paths was enough: %s", trail)
	}
	if lipgloss.Width("→ "+trail) > c.room()-4 {
		t.Fatalf("the trail is %d wide, want at most %d: %s", lipgloss.Width("→ "+trail), c.room()-4, trail)
	}
}

// A domain too long to sit beside both elided paths stays, and the oldest path
// goes instead.
func TestBreadcrumbKeepsTheDomainWhenItMustDrop(t *testing.T) {
	domain := "box.a-rather-long-name.example.com"
	c := &chrome{width: 64, step: 3, total: 4}
	c.answers = []answered{
		{step: 1, value: domain},
		{step: 2, value: "/tmp/s5n-demo/data"},
		{step: 2, value: "/tmp/s5n-demo/config"},
	}
	trail := c.trail(c.room() - 4)
	if !strings.HasPrefix(trail, domain) {
		t.Fatalf("the domain was not kept: %s", trail)
	}
	if !strings.Contains(trail, "/tmp/…/config") {
		t.Fatalf("the newest answer was not kept: %s", trail)
	}
	if !strings.Contains(trail, "…") {
		t.Fatalf("the dropped answer is not marked: %s", trail)
	}
	if lipgloss.Width("→ "+trail) > c.room()-4 {
		t.Fatalf("the trail is %d wide, want at most %d: %s", lipgloss.Width("→ "+trail), c.room()-4, trail)
	}
}

func TestElidePathKeepsTheEnds(t *testing.T) {
	for in, want := range map[string]string{
		"/srv/s5n/data":                  "/srv/…/data",
		"/tmp/s5n-demo/config":           "/tmp/…/config",
		"/srv/data":                      "/srv/data",
		"/data":                          "/data",
		"box.example.com":                "box.example.com",
		"/srv/a/very/long/path/keeps/on": "/srv/…/on",
	} {
		if got := elidePath(in); got != want {
			t.Fatalf("elidePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// stripANSI removes SGR sequences so a test can look at what a person reads.
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 'A' || s[j] > 'Z') && (s[j] < 'a' || s[j] > 'z') {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
