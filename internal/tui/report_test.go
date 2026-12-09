package tui

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/setup"
)

// sgr matches a renderer's escape sequences. It is not named ansi: that package
// is imported here through paint.go.
var sgr = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// strip turns the live renderer's output into the lines a terminal would show,
// without colour or cursor movement.
func strip(s string) []string {
	s = strings.ReplaceAll(s, "\r", "\n")
	s = sgr.ReplaceAllString(s, "")
	out := strings.Split(s, "\n")
	return out
}

// A row that waits on a person comes after the card under its own heading: it is
// the next thing to do, not part of the receipt.
func TestReporterReceiptPutsPendingAfterTheCard(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true, Yes: true})
	r.Phase("apply")
	r.Receipt("ok", []say.ReceiptRow{
		{Name: "qbittorrent/login", Result: "ok", Detail: "signed in"},
		{Name: "sonarr/downloadclient", Result: "ok", Detail: "created"},
		{Name: "plex/claim", Result: "pending", Detail: "no claim token"},
		{Name: "tautulli/plex", Result: "pending", Detail: "plex is not configured yet"},
	})
	r.Banner("seedbox ready", "box.example.com")
	r.Close()

	lines := strip(buf.String())
	card := indexPrefix(lines, "│ ✓ seedbox ready")
	finish := indexOf(lines, "  to finish")
	claim := indexOf(lines, "  ◌ plex/claim  no claim token")
	if card < 0 || finish < 0 || claim < 0 {
		t.Fatalf("missing a receipt line, a card or the to-finish list:\n%s", strings.Join(lines, "\n"))
	}
	if finish <= card || claim <= finish {
		t.Fatalf("pending rows are not after the card (card %d, heading %d, row %d):\n%s", card, finish, claim, strings.Join(lines, "\n"))
	}
	for _, want := range []string{"  ✓ wiring ok", "  ✓ qbittorrent/login  signed in", "  ✓ sonarr/downloadclient  created"} {
		if indexOf(lines, want) < 0 {
			t.Fatalf("receipt is missing %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
}

// A step that carries only the name its row will have still says what it is doing
// while it runs: every step that can take more than a moment draws its live line
// from the start, with how long it has taken, and ends as its row.
func TestANamedStepSaysItIsRunningWhileItRuns(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true, Yes: true, Now: clock})
	h := r.Start(say.Op{Name: "k0s v1.37.2"})
	live := stripANSI(buf.String())
	if !strings.Contains(live, "k0s v1.37.2") {
		t.Fatalf("a named step drew no live line before it finished:\n%q", live)
	}
	if !strings.Contains(live, "0s") {
		t.Fatalf("the live line does not say how long it has taken:\n%q", live)
	}
	mu.Lock()
	now = now.Add(41 * time.Second)
	mu.Unlock()
	h.Done("installed")
	r.Close()
	done := stripANSI(buf.String())
	for _, want := range []string{"✓ k0s v1.37.2", "installed · 41s"} {
		if !strings.Contains(done, want) {
			t.Fatalf("the step did not end as its row, missing %q:\n%s", want, done)
		}
	}
}

// Two steps in a row each leave their ✓ row: a step whose live line is replaced by
// the next one is still a step that happened, and the screen says so before it
// moves on.
func TestTwoStepsInARowEachLeaveTheirRow(t *testing.T) {
	for _, width := range []int{44, 80} {
		t.Run(fmt.Sprintf("%d columns", width), func(t *testing.T) {
			var buf bytes.Buffer
			r := NewReporter(ReporterOptions{Out: &buf, Width: width, NoColor: true, Yes: true})
			h := r.Start(say.Op{Name: "Envoy Gateway", Label: "installing Envoy Gateway"})
			h.Done("")
			h = r.Start(say.Op{Name: "cert-manager", Label: "installing cert-manager"})
			h.Done("")
			r.Close()

			lines := strip(buf.String())
			envoy := indexPrefix(lines, "✓ Envoy Gateway")
			certs := indexPrefix(lines, "✓ cert-manager")
			live := indexPrefix(lines, "  ⠋ installing cert-manager")
			if envoy < 0 || certs < 0 {
				t.Fatalf("a step left no row:\n%s", buf.String())
			}
			if live >= 0 && envoy > live {
				t.Fatalf("Envoy Gateway's row came after cert-manager's live line:\n%s", buf.String())
			}
		})
	}
}

// Every ✓ is one colour, the theme's accent, wherever it is drawn: the plan, a
// finished step, the chart and the card. The escape is not written down here,
// because the palette is the theme's and this is about the reporter using it.
func TestReporterUsesOneCheckColour(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, Yes: true})
	r.Phase("apply")
	r.Success("created namespace seedbox")
	h := r.Start(say.Op{Label: "installing s5n"})
	h.Done("applied: s5n revision 1")
	r.Receipt("ok", []say.ReceiptRow{{Name: "wiring", Result: "ok"}})
	r.Banner("seedbox ready", "box.example.com")
	r.Close()

	out := buf.String()
	// The escape accentStyle writes, so the check survives any palette: what must
	// not vary is the reporter's choice.
	painted := accentStyle.Render("✓")
	accent := painted[:strings.Index(painted, "✓")]
	total := 0
	for i := 0; i < len(out); i++ {
		if !strings.HasPrefix(out[i:], "✓") {
			continue
		}
		total++
		start := strings.LastIndex(out[:i], "\x1b[")
		if start < 0 || !strings.Contains(out[start:i], accent) {
			t.Fatalf("check mark %d is not accent-coloured (escape %q):\n%q", total, out[start:i], out)
		}
	}
	if total < 5 {
		t.Fatalf("expected check marks from every event, found %d:\n%q", total, out)
	}
}

func indexPrefix(lines []string, want string) int {
	for i, line := range lines {
		if strings.HasPrefix(line, want) {
			return i
		}
	}
	return -1
}

func indexOf(lines []string, want string) int {
	for i, line := range lines {
		if line == want {
			return i
		}
	}
	return -1
}

// Nothing the reporter prints sits at column 0 under a phase header: only the header
// lines are flush left, and every fact, plan, step, list, warning, receipt row and
// continuation starts at box's two columns like huh's fields.
func TestReporterNeverWritesAtColumnZero(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 96, NoColor: true, Yes: true})
	r.Phase("apply")
	r.Fact("kubeconfig", "/home/example/.kube/config")
	r.List("platform", []string{"gateway-api: auto -> install (no Gateway API CRDs)"})
	r.Plan("plan", []say.Item{{Mark: say.Install, Text: "Namespace seedbox (Pod Security restricted)"}})
	r.Diff([]say.Item{{Mark: say.Change, Text: "gateway.host: old.example.com -> box.example.com"}})
	r.Line("s5n in seedbox: first install")
	r.Muted("clean host: k0s v1.37.2+k0s.1 installed; using /var/lib/k0s/pki/admin.conf (k0s)")
	r.Warn("namespace seedbox does not enforce Pod Security restricted (no label): root's labels win")
	r.Success("created namespace seedbox (Pod Security restricted)")
	r.Chart("s5n", "0.2.0", "oci://ghcr.io/swizzin/charts/s5n:0.2.0")
	r.Created([]string{"/srv/s5n/data", "/srv/s5n/config", "/srv/s5n/config/radarr-4k"})
	r.Given([]string{"/srv/s5n/config/sonarr", "/srv/s5n/config/prowlarr"}, 1000, 1000)
	h := r.Start(say.Op{Label: "installing s5n in seedbox"})
	h.Detail("this run created it")
	h.Done("applied: s5n revision 1 in seedbox")
	r.Receipt("ok", []say.ReceiptRow{{Name: "qbittorrent/login", Result: "ok", Detail: "signed in"}, {Name: "plex/claim", Result: "pending", Detail: "no claim token"}})
	r.Banner("seedbox ready", "box.example.com")
	r.Close()

	for _, line := range strip(buf.String()) {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "╭") || strings.HasPrefix(line, "│") || strings.HasPrefix(line, "╰") {
			continue
		}
		if strings.HasPrefix(line, "box · s5n · ") {
			continue
		}
		// The chart row is a status row, which sits at the left like every block:
		// only the record lines under a phase are two columns in.
		if strings.HasPrefix(line, "✓ chart ") {
			continue
		}
		if !strings.HasPrefix(line, "  ") {
			t.Fatalf("line starts at column 0: %q\n%s", line, buf.String())
		}
	}
}

// Every line fits the terminal, as the plain transcript's do; 80 columns is the
// narrowest box supports.
func TestReporterNeverExceedsWidth(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 80, NoColor: true, Yes: true})

	r.Phase("cluster")
	r.Fact("kubeconfig", "/home/example/.kube/config")
	r.List("platform", []string{"gateway-api: auto -> install (no Gateway API CRDs)"})
	r.Plan("platform plan", []say.Item{
		{
			Mark: say.Install,
			Text: "Envoy Gateway 1.9.3, the front door every app is reached through",
			Children: []say.Item{
				{Mark: say.Install, Text: "the s5n gateway, answering HTTP on 80"},
				{Mark: say.Question, Text: "Gateway s5n-gateway/s5n getting an address"},
			},
		},
		{
			Mark: say.Question,
			Text: "MetalLB 0.16.1, which gives the gateway this node's address, unless the Gateway gets an address without it",
			Children: []say.Item{
				{Mark: say.Question, Text: "an address pool holding only this node's IP, announced on the local network"},
			},
		},
		{Mark: say.Warning, Text: "Plex is not installed by this version of box; configure it by hand and run bootstrap again"},
	})
	h := r.Start(say.Op{Label: "waiting for the Gateway to report an address", Budget: 15 * time.Second})
	time.Sleep(120 * time.Millisecond)
	h.Done("")
	r.Created([]string{"/srv/s5n/data", "/srv/s5n/config", "/srv/s5n/config/qbittorrent", "/srv/s5n/config/sonarr", "/srv/s5n/config/radarr-4k", "/srv/s5n/config/prowlarr", "/srv/s5n/config/plex"})
	r.Given([]string{"/srv/s5n/config/sonarr"}, 1000, 1000)
	if _, err := r.Confirm("create /srv/s5n/data on that filesystem?", false); err != nil {
		t.Fatal(err)
	}
	r.Banner("seedbox ready", "box.example.com")
	r.Error(errors.New("the Gateway has no address: its Service has no LoadBalancer address, and box has nothing left to install for it"))
	r.Close()

	for _, line := range strip(buf.String()) {
		if w := lipgloss.Width(line); w > 80 {
			t.Fatalf("line is %d columns wide:\n%q", w, line)
		}
	}
}

// The same things in box's voice: the section frame, the ✓ record lines, the card.
func TestReporterLooksLikeBox(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true, Yes: true})
	r.Phase("cluster")
	r.Success("platform ready")
	if _, err := r.Confirm("install the platform layer?", false); err != nil {
		t.Fatal(err)
	}
	r.Banner("seedbox ready", "box.example.com")
	r.Close()

	got := buf.String()
	for _, want := range []string{"box · s5n · cluster", "✓ platform ready", "✓ install the platform layer?", "seedbox ready", "box.example.com"} {
		if !strings.Contains(got, want) {
			t.Fatalf("output is missing %q:\n%s", want, got)
		}
	}
}

// A plan's sub-steps sit two columns past their item's text with their own marks,
// and a child that runs past the terminal keeps its indent, never column 0.
func TestReporterPlanIndentsChildren(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 80, NoColor: true, Yes: true})
	r.Plan("platform plan", []say.Item{
		{
			Mark: say.Install,
			Text: "Envoy Gateway 1.9.3, the front door every app is reached through",
			Children: []say.Item{
				{Mark: say.Install, Text: "the s5n gateway, answering HTTP on 80"},
				{Mark: say.Question, Text: "an address pool holding only this node's IP, announced on the local network"},
			},
		},
	})
	r.Close()

	lines := strip(buf.String())
	if got := indexOf(lines, "  + Envoy Gateway 1.9.3, the front door every app is reached through"); got < 0 {
		t.Fatalf("the item is not at box's two columns:\n%s", strings.Join(lines, "\n"))
	}
	parent := indexOf(lines, "  + Envoy Gateway 1.9.3, the front door every app is reached through")
	if indexOf(lines, "      + the s5n gateway, answering HTTP on 80") < parent {
		t.Fatalf("the first child is not under its item:\n%s", strings.Join(lines, "\n"))
	}
	// The long child wraps, its continuation keeping the child's indent.
	var wrapped []string
	for _, line := range lines[parent+1:] {
		if strings.HasPrefix(line, "      ") {
			wrapped = append(wrapped, line)
		}
	}
	if len(wrapped) < 3 {
		t.Fatalf("the two children and their wrapped line are not all indented under the item:\n%s", strings.Join(lines, "\n"))
	}
	if !strings.HasPrefix(wrapped[0], "      + ") || !strings.HasPrefix(wrapped[1], "      ? ") {
		t.Fatalf("a child lost its mark or its indent: %q", wrapped)
	}
	if !strings.HasPrefix(wrapped[2], "        ") || strings.TrimSpace(wrapped[2]) != "network" {
		t.Fatalf("the wrapped child line reads %q:\n%s", wrapped[2], strings.Join(lines, "\n"))
	}
	for _, line := range lines {
		if w := lipgloss.Width(line); w > 80 {
			t.Fatalf("line is %d columns wide: %q", w, line)
		}
	}
}

// A bare enter takes the default the flow chose: yes for the one install, no for
// changing a box that is serving.
func TestReporterConfirmTakesTheDefaultTheFlowChose(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 80, NoColor: true, In: strings.NewReader("\n")})
	r.ui.accessible = true
	ok, err := r.Confirm("install the platform and alice's seedbox?", true)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("an empty answer over a yes default came back no")
	}
	r.Close()
	text := stripANSI(buf.String())
	for _, want := range []string{"? install the platform and alice's seedbox? [Y/n]", "✓ install the platform and alice's seedbox?  yes"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the confirm is missing %q:\n%s", want, text)
		}
	}
}

// A header opens with exactly one empty line and never two: a section's line is the
// one the setup questions draw, so the gap is counted once for both.
func TestEveryMastheadOpensWithOneBlankLine(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true, Yes: true})
	r.Phase("cluster")
	r.Success("clean host: k0s v1.37.2+k0s.1 installed")
	r.Phase("platform")
	r.Plan("platform plan", []say.Item{{Mark: say.Install, Text: "MetalLB, which gives the gateway this node's address"}})
	// Two sections in a row: the second must not stack a second gap.
	r.Phase("apply")
	// A finished step, then init's first question: the question's masthead is the
	// same box as a section's.
	r.Chart("s5n", "0.5.0", "oci://ghcr.io/swizzin/charts/s5n:0.5.0")
	r.ui.accessible = true
	r.ui.in = strings.NewReader("box.example.com\n")
	r.ui.Step(1, 4, "what domain will this box answer on?")
	if _, err := r.ui.Input(setup.Input{Key: "gateway.host", Prompt: "domain"}); err != nil {
		t.Fatal(err)
	}
	r.Close()

	lines := strip(buf.String())
	var heads []int
	for i, line := range lines {
		if strings.HasPrefix(line, "box · s5n · ") {
			heads = append(heads, i)
		}
	}
	if len(heads) != 4 {
		t.Fatalf("%d headers, want 4 (cluster, platform, apply, the setup question):\n%s", len(heads), strings.Join(lines, "\n"))
	}
	if heads[0] != 0 {
		t.Fatalf("the first header is printed under %q", lines[0])
	}
	for _, at := range heads[1:] {
		if lines[at-1] != "" {
			t.Fatalf("the masthead at line %d has no empty line above it: %q\n%s", at, lines[at-1], strings.Join(lines, "\n"))
		}
		if at >= 2 && lines[at-2] == "" {
			t.Fatalf("the masthead at line %d has two empty lines above it\n%s", at, strings.Join(lines, "\n"))
		}
	}
}

// A table as the transcript draws it, plus colour: glyph, padded name, wrapped
// facts.
func TestReporterTable(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 60, NoColor: true, Yes: true})
	r.Table("2 apps", []say.TableRow{
		{Glyph: "✓", Name: "sonarr", Facts: []string{"5.2 MiB", "1,562 paths"}},
		{Glyph: "✓", Name: "qbittorrent", Facts: []string{"571.0 MiB"}},
	})
	r.Close()

	lines := strip(buf.String())
	for _, want := range []string{"2 apps", "  ✓ sonarr       5.2 MiB · 1,562 paths", "  ✓ qbittorrent  571.0 MiB"} {
		if indexOf(lines, want) < 0 {
			t.Fatalf("table is missing %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
}

// A long fact wraps under the facts column, so the name column stays a column.
func TestReporterTableWrapsUnderTheFacts(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 40, NoColor: true, Yes: true})
	r.Table("", []say.TableRow{{Glyph: "!", Name: "sonarr, radarr", Facts: []string{strings.Repeat("word ", 12)}}})
	r.Close()

	lines := strip(buf.String())
	first := indexPrefix(lines, "  ! sonarr, radarr  word")
	if first < 0 {
		t.Fatalf("the row did not start with its name and the first fact:\n%s", strings.Join(lines, "\n"))
	}
	wrapped := indexPrefix(lines, "                    word")
	if wrapped < 0 {
		t.Fatalf("the fact did not wrap under the facts column:\n%s", strings.Join(lines, "\n"))
	}
}

// The transcript's table with columns: the heading in the name column, each heading
// over its facts, and the last column wrapped at the terminal's width.
func TestReporterGroupIsTheTranscriptsTable(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 80, NoColor: true, Yes: true})
	r.Group(say.Group{
		Title:   "apps",
		Columns: []string{"carries", "changes"},
		Rows: []say.TableRow{
			{Name: "autobrr", Facts: []string{"1.5 GiB", "2 addresses · login → s5n"}},
			{Name: "radarr", Facts: []string{"34.0 MiB", `2,930 paths · 1 address · keeps download client "qBT" · keeps its API key`}},
		},
	})
	r.Note("2 notes · 4 other workloads stay behind · 2 values left as they are · --details")
	r.Close()

	lines := strip(buf.String())
	for i, line := range lines {
		if len([]rune(line)) > 80 {
			t.Fatalf("line %d is wider than the terminal: %q", i, line)
		}
	}
	if got, want := lines[0], "  apps     carries   changes"; got != want {
		t.Fatalf("heading = %q, want %q", got, want)
	}
	if got, want := lines[1], "  · autobrr  1.5 GiB   2 addresses · login → s5n"; got != want {
		t.Fatalf("first row = %q, want %q", got, want)
	}
	// The last column wraps under itself, so the words line up with the facts above.
	if got := indexPrefix(lines, `  · radarr   34.0 MiB  2,930 paths · 1 address · keeps download client`); got < 0 {
		t.Fatalf("the long row is not in the table:\n%s", strings.Join(lines, "\n"))
	}
	if got := indexPrefix(lines, "                       keeps its API key"); got < 0 {
		t.Fatalf("the wrapped part does not hang under the facts column:\n%s", strings.Join(lines, "\n"))
	}
	if got := indexPrefix(lines, "  2 notes · 4 other workloads"); got < 0 {
		t.Fatalf("no note:\n%s", strings.Join(lines, "\n"))
	}
}

// A name longer than any other takes the block's column with it, and nothing is
// moved to a line of its own.
func TestReporterTableWidensForALongName(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true, Yes: true})
	r.Table("", []say.TableRow{
		{Glyph: "✓", Name: "box.example.test", Facts: []string{"https (Let's Encrypt)"}},
		{Glyph: "!", Name: "an-app-host-name-that-is-longer-than-the-column", Facts: []string{"http only"}},
	})
	r.Close()
	lines := strip(buf.String())
	if got, want := lines[0], "  ✓ box.example.test                                 https (Let's Encrypt)"; got != want {
		t.Fatalf("row 0 = %q, want %q", got, want)
	}
	if got, want := lines[1], "  ! an-app-host-name-that-is-longer-than-the-column  http only"; got != want {
		t.Fatalf("row 1 = %q, want %q", got, want)
	}
}

// A run ends the same way: one `!` label, then the rows, each command under its
// row.
func TestReporterToFinishIsOneBlock(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 80, NoColor: true, Yes: true})
	r.ToFinish([]say.Row{
		{Mark: say.MarkNeeds, Name: "certificates", Facts: []string{"add a DNS record for box.example.test"}, Command: "box configure"},
		{Mark: say.MarkNeeds, Name: "updates", Facts: []string{"run this from cron every 15 minutes"}, Command: "box update --timer"},
	})
	r.Close()
	lines := strip(buf.String())
	want := []string{
		"  ! to finish",
		"    certificates  add a DNS record for box.example.test",
		"                  $ box configure",
		"    updates       run this from cron every 15 minutes",
		"                  $ box update --timer",
	}
	for i, w := range want {
		if lines[i] != w {
			t.Fatalf("line %d = %q, want %q:\n%s", i, lines[i], w, strings.Join(lines, "\n"))
		}
	}
}

// The questions a command asks after its sections are the same run: they draw on the
// reporter's UI, so the masthead's blank line is counted against the rows already
// printed instead of opening the transcript with one.
func TestThePrompterIsTheReportersOwnUI(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true})
	r.Chart("s5n", "0.5.0", "oci://example.com/charts/s5n:0.5.0")
	ui := r.Prompter()
	ui.accessible = true
	ui.in = strings.NewReader("box.example.com\n")
	ui.Step(1, 4, "what domain will this box answer on?")
	if _, err := ui.Input(setup.Input{Key: "gateway.host", Prompt: "domain"}); err != nil {
		t.Fatal(err)
	}
	r.Close()

	lines := strip(buf.String())
	for i, line := range lines {
		if !strings.HasPrefix(line, "box · s5n · seedbox setup") {
			continue
		}
		if i == 0 || lines[i-1] != "" {
			t.Fatalf("the question's masthead has no empty line above it:\n%s", strings.Join(lines, "\n"))
		}
		return
	}
	t.Fatalf("the question drew no masthead:\n%s", strings.Join(lines, "\n"))
}

// A confirm belongs to the section it follows: the header is on screen already, so
// the question is drawn without printing "box · s5n · apply" a second time.
func TestAConfirmDoesNotRepeatItsSectionHeader(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true})
	r.Phase("apply")
	r.Diff([]say.Item{{Mark: say.Change, Text: "wiring.timeoutSeconds: 300 -> 600"}})
	r.ui.accessible = true
	r.ui.in = strings.NewReader("y\n")
	if _, err := r.Confirm("apply s5n in s5n-alice?", true); err != nil {
		t.Fatal(err)
	}
	r.Close()

	text := stripANSI(buf.String())
	if got := strings.Count(text, "box · s5n · apply"); got != 1 {
		t.Fatalf("the section header is printed %d times, want once:\n%s", got, text)
	}
	if !strings.Contains(text, "apply s5n in s5n-alice?") {
		t.Fatalf("the confirm is missing:\n%s", text)
	}
}

// A step that finishes while another one is drawing ends on its own line: its row
// is written under the live line, never run into the spinner's counter.
func TestAStepFinishingUnderAnotherGetsItsOwnLine(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true, Sample: time.Hour})
	first := r.Start(say.Op{Name: "first", Label: "the first step"})
	second := r.Start(say.Op{Name: "second", Label: "the second step"})
	// The first handle is finished after the second started: a slow step whose row
	// lands while the next is already counting.
	first.Done("late")
	second.Done("")
	r.Close()

	lines := strip(buf.String())
	found := false
	for _, line := range lines {
		if !strings.Contains(line, "first") {
			continue
		}
		found = true
		if strings.Contains(line, "second") {
			t.Fatalf("the finished row runs into the live line: %q\n%s", line, strings.Join(lines, "\n"))
		}
	}
	if !found {
		t.Fatalf("the first step left no row:\n%s", strings.Join(lines, "\n"))
	}
}

// A section's header is drawn once: the confirm that ends a re-run's platform plan
// asks its question under the same header rather than printing it again.
func TestASectionsConfirmDoesNotRepeatItsHeader(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{In: strings.NewReader("\n"), Out: &buf, Width: 100, NoColor: true})
	r.ui.accessible = true
	r.Phase("platform")
	if _, err := r.Confirm("install the platform layer?", false); err != nil {
		t.Fatal(err)
	}
	r.Close()
	if got := strings.Count(buf.String(), "box · s5n · platform"); got != 1 {
		t.Fatalf("the platform header is drawn %d times, want once:\n%s", got, buf.String())
	}
}

// The chart row is a row like any other: at the left of the screen, in the same
// name column, never indented under the block above it.
func TestTheChartRowSitsInTheNameColumn(t *testing.T) {
	var buf bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &buf, Width: 100, NoColor: true, Yes: true})
	r.Rows([]say.Row{{Mark: say.MarkNote, Name: "config", State: "new", Facts: []string{"/etc/s5n/box.yaml"}}})
	r.Chart("s5n", "0.8.0", "oci://ghcr.io/swizzin/charts/s5n:0.8.0")
	r.Close()

	lines := strip(buf.String())
	at := indexPrefix(lines, "✓ chart")
	if at < 0 {
		t.Fatalf("no chart row:\n%s", strings.Join(lines, "\n"))
	}
	want := "✓ chart          s5n 0.8.0 (oci://ghcr.io/swizzin/charts/s5n:0.8.0)"
	if lines[at] != want {
		t.Fatalf("chart row = %q, want %q", lines[at], want)
	}
}
