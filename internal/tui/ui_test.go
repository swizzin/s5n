package tui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"

	"github.com/swizzin/s5n/internal/setup"
)

// line drives one form as huh's line mode does: a scripted reader and a buffer for
// what a person would see. Each Prompter call is one form.
func line(input string) (*UI, *bytes.Buffer) {
	var out bytes.Buffer
	u := New(Options{In: strings.NewReader(input), Out: &out})
	u.accessible = true
	return u, &out
}

func TestInputTakesTheAnswerAndShowsTheChrome(t *testing.T) {
	u, out := line("  box.example.com  \n")
	u.Step(1, 3, "what domain will this box answer on?")
	got, err := u.Input(setup.Input{
		Key:      "gateway.host",
		Prompt:   "domain",
		Help:     "the name friends type",
		Default:  "box.example.com",
		Validate: func(s string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "box.example.com" {
		t.Fatalf("answer = %q, want the trimmed value", got)
	}
	text := stripANSI(out.String())
	// huh's line mode prints titles but not descriptions, so a description is
	// checked on the themed field, not here.
	for _, want := range []string{"box · s5n · seedbox setup", "what domain will this box answer on?", "domain"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the output is missing %q:\n%s", want, text)
		}
	}
}

// huh clears its drawing when a form ends, so each finished question leaves one
// compact record: what was asked, then the answer as a person would say it.
func TestAnsweredFieldsLeaveTheirAnswerInTheScrollback(t *testing.T) {
	u, out := line("\n")
	if _, err := u.Input(setup.Input{Key: "gateway.host", Prompt: "domain", Default: "box.example.com"}); err != nil {
		t.Fatal(err)
	}
	if text := stripANSI(out.String()); !strings.Contains(text, "✓ domain  box.example.com") {
		t.Fatalf("the input's record is missing:\n%s", text)
	}

	u, out = line("\n")
	if _, err := u.Confirm(setup.Confirm{
		Prompt:      "create /srv/s5n/data on that filesystem?",
		Default:     false,
		Affirmative: "create it",
		Negative:    "stop here",
	}); err != nil {
		t.Fatal(err)
	}
	if text := stripANSI(out.String()); !strings.Contains(text, "✓ create /srv/s5n/data on that filesystem?  stop here") {
		t.Fatalf("the confirm's record is missing:\n%s", text)
	}

	u, out = line("\n")
	if _, err := u.Select(setup.Select{
		Key:     "kind",
		Prompt:  "which kind?",
		Options: []setup.Option{{Value: "hd", Label: "high definition"}, {Value: "4k", Label: "4k"}},
		Default: "4k",
	}); err != nil {
		t.Fatal(err)
	}
	if text := stripANSI(out.String()); !strings.Contains(text, "✓ which kind?  4k") {
		t.Fatalf("the select's record is missing:\n%s", text)
	}

	u, out = line("0\n")
	if _, err := u.MultiSelect(setup.MultiSelect{
		Key:      "apps",
		Prompt:   "which apps should this box have",
		Options:  []setup.Option{{Value: "qbittorrent", Label: "qbittorrent"}, {Value: "sonarr", Label: "sonarr"}, {Value: "radarr", Label: "radarr"}},
		Selected: []string{"qbittorrent", "radarr"},
		Min:      1,
	}); err != nil {
		t.Fatal(err)
	}
	if text := stripANSI(out.String()); !strings.Contains(text, "✓ apps  qbittorrent, radarr") {
		t.Fatalf("the multi-select's record is missing:\n%s", text)
	}
}

// A record line keeps its title on a word boundary and its answer in words: at a
// phone's width the answer must never land in the column the title leaves, one
// glyph per line.
func TestARecordLineWrapsAndNeverDrawsOneGlyphPerLine(t *testing.T) {
	for _, width := range []int{80, 44, 30} {
		t.Run(fmt.Sprintf("%d columns", width), func(t *testing.T) {
			var out bytes.Buffer
			u := New(Options{Out: &out, Width: width})
			u.recordSecret("Where should box post notices? A URL, or Enter to skip", "", true)
			u.record("login name", "example")
			text := stripANSI(out.String())

			for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
				if w := lipgloss.Width(line); w > width {
					t.Errorf("%d-column line in a %d-column terminal: %q", w, width, line)
				}
				// A line that holds one glyph of the answer is the bug: the
				// answer was wrapped in a column of nothing.
				switch strings.TrimSpace(line) {
				case "•", "(", ")", "h", "i", "d", "e", "n", "….", "…":
					t.Errorf("a line holds one glyph: %q\n%s", line, text)
				}
			}
			if !strings.Contains(text, hidden) {
				t.Errorf("the hidden answer is not on one line at %d columns:\n%s", width, text)
			}
			// The title still reads as its words, on one line or across a wrap.
			joined := strings.Join(strings.Fields(text), " ")
			if !strings.Contains(joined, "Where should box post notices?") {
				t.Errorf("the title does not wrap at words:\n%s", text)
			}
			if !strings.Contains(text, "✓ login name  example") {
				t.Errorf("a short record does not keep its one line:\n%s", text)
			}
		})
	}
}

// The value is not an argument to the function Secret uses, so no path prints it.
func TestAnsweredRecordNeverShowsASecret(t *testing.T) {
	var out bytes.Buffer
	u := New(Options{Out: &out})
	u.recordSecret("claim token", "", true)
	text := stripANSI(out.String())
	if !strings.Contains(text, "✓ claim token  •••• (hidden)") {
		t.Fatalf("the secret's record is missing the mask:\n%s", text)
	}
	if strings.Contains(text, "claim-") {
		t.Fatalf("a secret value reached the record:\n%s", text)
	}
}

// An optional secret answered with nothing is no secret at all: the record says the
// word the question offered ("none"), never a hidden value the person did not give.
func TestAnEmptyOptionalSecretRecordsItsWord(t *testing.T) {
	var out bytes.Buffer
	u := New(Options{Out: &out})
	u.in = strings.NewReader("\n")
	u.accessible = true
	answer, err := u.Secret(setup.Secret{Key: "notices.url", Prompt: "notice URL", Optional: true, Empty: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if answer != "" {
		t.Fatalf("answer = %q, want none", answer)
	}
	text := stripANSI(out.String())
	if !strings.Contains(text, "✓ notice URL  none") {
		t.Fatalf("a blank optional answer does not read as none:\n%s", text)
	}
	if strings.Contains(text, hidden) {
		t.Fatalf("a blank optional answer is recorded as hidden:\n%s", text)
	}
}

func TestInputShowsTheFlowValidation(t *testing.T) {
	u, out := line("seedbox\nbox.example.com\n")
	got, err := u.Input(setup.Input{
		Key:    "gateway.host",
		Prompt: "domain",
		Validate: func(s string) error {
			if !strings.Contains(s, ".") {
				return errors.New("that is not a host name")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "box.example.com" {
		t.Fatalf("answer = %q, want the second try", got)
	}
	if !strings.Contains(stripANSI(out.String()), "that is not a host name") {
		t.Fatalf("the flow's error was not shown:\n%s", out.String())
	}
}

func TestConfirmUsesTheDefaultAndTheFlowLabels(t *testing.T) {
	u, out := line("\n")
	got, err := u.Confirm(setup.Confirm{
		Prompt:      "create /srv/s5n/data on that filesystem?",
		Default:     false,
		Affirmative: "create it",
		Negative:    "stop here",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got {
		t.Fatal("an empty answer took the unsafe choice")
	}
	text := stripANSI(out.String())
	// The line mode asks y/n with the default marked, and an empty answer takes
	// the safe choice. The `?` is the question's mark in the gutter (rule 1).
	for _, want := range []string{"? create /srv/s5n/data on that filesystem? [y/N]", "✓ create /srv/s5n/data on that filesystem?  stop here"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the confirm is missing %q:\n%s", want, text)
		}
	}

	u, _ = line("y\n")
	if got, err := u.Confirm(setup.Confirm{Prompt: "go?"}); err != nil || !got {
		t.Fatalf("yes answered %v, %v", got, err)
	}
}

// A yes default is taken by a bare enter, and the form draws the [Y/n] the plain
// prompt writes.
func TestConfirmStartsOnTheDefaultTheFlowChose(t *testing.T) {
	u, out := line("\n")
	got, err := u.Confirm(setup.Confirm{
		Prompt:      "install the platform and alice's seedbox?",
		Default:     true,
		Affirmative: "install it",
		Negative:    "stop here",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !got {
		t.Fatal("an empty answer did not take the yes default")
	}
	text := stripANSI(out.String())
	for _, want := range []string{"? install the platform and alice's seedbox? [Y/n]", "✓ install the platform and alice's seedbox?  install it"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the confirm is missing %q:\n%s", want, text)
		}
	}
}

func TestSelectMapsValuesAndKeepsTheDefault(t *testing.T) {
	u, out := line("\n")
	got, err := u.Select(setup.Select{
		Key:    "kind",
		Prompt: "which kind?",
		Options: []setup.Option{
			{Value: "hd", Label: "high definition", Help: "smaller files"},
			{Value: "4k", Label: "4k", Help: "bigger files"},
		},
		Default: "4k",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "4k" {
		t.Fatalf("answer = %q, want the default's value, not its label", got)
	}
	text := stripANSI(out.String())
	for _, want := range []string{"1. high definition  smaller files", "2. 4k               bigger files"} {
		if !strings.Contains(text, want) {
			t.Fatalf("option %q is not in the transcript:\n%s", want, text)
		}
	}
}

func TestMultiSelectStartsFromTheSelectedOptions(t *testing.T) {
	u, out := line("0\n")
	got, err := u.MultiSelect(setup.MultiSelect{
		Key:    "apps",
		Prompt: "which apps should this box have",
		Options: []setup.Option{
			{Value: "qbittorrent", Label: "qbittorrent", Help: "the download client"},
			{Value: "sonarr", Label: "sonarr", Help: "TV"},
			{Value: "radarr", Label: "radarr", Help: "films"},
		},
		Selected: []string{"qbittorrent", "radarr"},
		Min:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "qbittorrent,radarr" {
		t.Fatalf("answer = %v, want the preselected pair in catalog order", got)
	}
	// The hint is the description, which the line mode drops; the marks it shows.
	if !strings.Contains(stripANSI(out.String()), "✓ qbittorrent") {
		t.Fatalf("the preselected option is not marked:\n%s", stripANSI(out.String()))
	}
}

func TestMultiSelectTogglesOneOn(t *testing.T) {
	u, _ := line("2\n")
	got, err := u.MultiSelect(setup.MultiSelect{
		Key: "apps",
		Options: []setup.Option{
			{Value: "qbittorrent", Label: "qbittorrent"},
			{Value: "sonarr", Label: "sonarr"},
			{Value: "radarr", Label: "radarr"},
		},
		Selected: []string{"qbittorrent", "radarr"},
		Min:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "qbittorrent,sonarr,radarr" {
		t.Fatalf("answer = %v, want sonarr added in catalog order", got)
	}
}

func TestTooFewNamesTheMinimum(t *testing.T) {
	if err := tooFew(2, 3); err != nil {
		t.Fatalf("three for a minimum of two: %v", err)
	}
	if err := tooFew(2, 1); err == nil || err.Error() != "at least 2 apps needed" {
		t.Fatalf("error = %v, want the line prompt's wording", err)
	}
	if err := tooFew(1, 0); err == nil || err.Error() != "at least 1 app needed" {
		t.Fatalf("error = %v, want the singular", err)
	}
}

// huh draws a field's error in the group's footer, outside the field's indent, so
// the theme adds it; both modes keep the same alignment.
func TestValidationErrorIsIndentedWithTheField(t *testing.T) {
	for _, plain := range []bool{false, true} {
		if got := huhTheme(plain).Focused.ErrorMessage.GetPaddingLeft(); got != 2 {
			t.Fatalf("plain=%v: the error is indented %d columns, want the field's 2", plain, got)
		}
	}
}

func TestCancelMapsAHuhAbortOnlyOnce(t *testing.T) {
	if got := cancel(huh.ErrUserAborted); !errors.Is(got, setup.ErrCancelled) {
		t.Fatalf("huh's abort became %v, want setup.ErrCancelled", got)
	}
	if got := cancel(io.EOF); !errors.Is(got, io.EOF) {
		t.Fatalf("an unrelated error was rewritten: %v", got)
	}
}

func TestKeyMapQuitsOnEscAndCtrlC(t *testing.T) {
	keys := keyMap().Quit.Keys()
	if !contains(keys, "esc") || !contains(keys, "ctrl+c") {
		t.Fatalf("quit keys = %v, want esc and ctrl+c", keys)
	}
}

func TestStepMovesTheMasthead(t *testing.T) {
	u, out := line("x\n")
	u.Step(1, 4, "first")
	if _, err := u.Input(setup.Input{Key: "one", Prompt: "one"}); err != nil {
		t.Fatal(err)
	}
	u.Step(2, 4, "second")
	if _, err := u.Input(setup.Input{Key: "two", Prompt: "two"}); err != nil {
		t.Fatal(err)
	}
	text := stripANSI(out.String())
	if !strings.Contains(text, "box · s5n · seedbox setup") || !strings.Contains(text, "second") {
		t.Fatalf("the second masthead is wrong:\n%s", text)
	}
	if !strings.Contains(text, "→ x") {
		t.Fatalf("the breadcrumb does not carry the first answer:\n%s", text)
	}
}

func TestPathCheckIsTheTranscriptsTable(t *testing.T) {
	var out bytes.Buffer
	// Wide enough to keep every line whole: this is about what the block says.
	u := New(Options{Out: &out, Width: 100})
	u.Step(2, 4, "where should your data and settings live?")
	err := u.ShowPathCheck(setup.PathCheck{
		Reports: []setup.PathReport{
			{
				Kind:       "data",
				Path:       "/srv/s5n/data",
				Mount:      setup.Mount{Major: 8, Minor: 1, Point: "/", FSType: "ext4", Source: "/dev/sda1"},
				Free:       900 * 1024 * 1024 * 1024,
				OnRoot:     true,
				SameDevice: true,
			},
			{
				Kind:    "config",
				Path:    "/srv/s5n/config",
				Exists:  true,
				Owner:   "1000:1000",
				Mount:   setup.Mount{Major: 8, Minor: 2, Point: "/srv", FSType: "btrfs", Source: "/dev/sdb1"},
				Free:    400 * 1024 * 1024 * 1024,
				Summary: "holds 2 entries at the top level: appdata, media\n          note: owned 0:0, not the box's 1000:1000; the apps cannot write there as it is",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := stripANSI(out.String())
	// One row per path, the columns the transcript prints (rule 13).
	for _, want := range []string{
		"box · s5n · seedbox setup",
		"where things live",
		"  kind    path             state   device     fs     free",
		"  data    /srv/s5n/data    new     /dev/sda1  ext4   900.0 GiB free",
		"  config  /srv/s5n/config  exists  /dev/sdb1  btrfs  400.0 GiB free",
		"⚠ mount point is / — writing here grows the system disk",
		"holds 2 entries at the top level: appdata, media",
		"note: owned 0:0, not the box's 1000:1000; the apps cannot write there as it is",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the path block is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "shares the root device") {
		t.Fatalf("a path on / is warned about twice:\n%s", text)
	}
	if got := strings.Count(text, "that is the root filesystem"); got != 0 {
		t.Fatalf("the table printed the transcript's wording of the same warning %d times:\n%s", got, text)
	}
}

func TestPathCheckSharesTheRootDeviceWarns(t *testing.T) {
	var out bytes.Buffer
	u := New(Options{Out: &out})
	err := u.ShowPathCheck(setup.PathCheck{Reports: []setup.PathReport{{
		Kind:       "config",
		Path:       "/srv/s5n/config",
		Mount:      setup.Mount{Major: 8, Minor: 1, Point: "/srv", FSType: "ext4"},
		Free:       10 << 30,
		SameDevice: true,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stripANSI(out.String()), "⚠ shares the root device (8:1) — filling it takes the host down") {
		t.Fatalf("the same-device warning is missing:\n%s", stripANSI(out.String()))
	}
}

// pathCheckOverEighty is a report whose ownership note runs past 80 columns.
func pathCheckOverEighty() setup.PathCheck {
	return setup.PathCheck{
		Reports: []setup.PathReport{{
			Kind:    "config",
			Path:    "/srv/s5n/config",
			Exists:  true,
			Owner:   "1000:1000",
			Mount:   setup.Mount{Major: 8, Minor: 2, Point: "/srv", FSType: "btrfs", Source: "/dev/sdb1"},
			Free:    400 * 1024 * 1024 * 1024,
			Summary: "holds 2 entries at the top level: appdata, media\n          note: owned 0:0, not the box's 1000:1000; the apps cannot write there as it is",
		}},
	}
}

// The ownership note is a box-drawn line, so it wraps to the terminal and its
// continuation keeps the indent.
func TestPathCheckWrapsAtEightyColumns(t *testing.T) {
	var out bytes.Buffer
	u := New(Options{Out: &out, Width: 80})
	if err := u.ShowPathCheck(pathCheckOverEighty()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(stripANSI(out.String()), "\n"), "\n")
	for _, line := range lines {
		if lipgloss.Width(line) > 80 {
			t.Fatalf("%d-column line in an 80-column report: %q", lipgloss.Width(line), line)
		}
	}
	text := strings.Join(lines, "\n")
	if strings.Contains(text, "downloads/<category>") {
		t.Fatalf("the path block still carries the line about the first start:\n%s", text)
	}
	if !strings.Contains(text, "          note: owned 0:0, not the box's 1000:1000; the apps cannot write there\n          as it is") {
		t.Fatalf("the ownership note does not wrap under its column:\n%s", text)
	}
}

// At 100 columns the same lines fit, and nothing wraps that need not.
func TestPathCheckUsesWiderTerminals(t *testing.T) {
	var out bytes.Buffer
	u := New(Options{Out: &out, Width: 100})
	if err := u.ShowPathCheck(pathCheckOverEighty()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(stripANSI(out.String()), "\n"), "\n")
	for _, line := range lines {
		if lipgloss.Width(line) > 100 {
			t.Fatalf("%d-column line in a 100-column report: %q", lipgloss.Width(line), line)
		}
	}
	if !strings.Contains(strings.Join(lines, "\n"), "          note: owned 0:0, not the box's 1000:1000; the apps cannot write there as it is") {
		t.Fatalf("the ownership note was wrapped at 100 columns:\n%s", strings.Join(lines, "\n"))
	}
}

func TestNoColorIsHonouredOnEveryLine(t *testing.T) {
	var out bytes.Buffer
	u := New(Options{Out: &out, NoColor: true})
	u.accessible = true
	u.Step(1, 3, "what domain will this box answer on?")
	if _, err := u.Input(setup.Input{Key: "gateway.host", Prompt: "domain", Default: "box.example.com"}); err != nil {
		t.Fatal(err)
	}
	shown := out.String()
	if strings.Contains(shown, "\x1b[38;2;") || strings.Contains(shown, "\x1b[48;2;") {
		t.Fatalf("NO_COLOR still emitted colour:\n%q", shown)
	}
	if !strings.Contains(stripANSI(shown), "box · s5n") {
		t.Fatalf("the plain header lost box's name:\n%s", stripANSI(shown))
	}
}

func TestOptionKeysPadTheHelpColumn(t *testing.T) {
	keys := optionKeys([]setup.Option{
		{Value: "a", Label: "qBittorrent", Help: "the download client"},
		{Value: "b", Label: "qui", Help: "torrent web ui"},
		{Value: "c", Label: "plex"},
	})
	if len(keys) != 3 {
		t.Fatalf("%d options, want 3", len(keys))
	}
	if keys[0].Key != "qBittorrent  the download client" {
		t.Fatalf("first key = %q", keys[0].Key)
	}
	if keys[1].Key != "qui          torrent web ui" {
		t.Fatalf("second key is not padded to the same column: %q", keys[1].Key)
	}
	if keys[2].Key != "plex" || keys[2].Value != "c" {
		t.Fatalf("an option without help should be its label alone: %+v", keys[2])
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// An empty box is an answer the scrollback must carry, and the transcript drops a
// record line with no value, so the picker says "apps  none".
func TestMultiSelectRecordsNothingIsAnswered(t *testing.T) {
	u, out := line("\n")
	got, err := u.MultiSelect(setup.MultiSelect{
		Key:     "apps",
		Options: []setup.Option{{Value: "sonarr", Label: "sonarr"}},
		Min:     0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("answer = %v, want no apps", got)
	}
	if text := stripANSI(out.String()); !strings.Contains(text, "apps  none") {
		t.Fatalf("the transcript does not record the empty answer:\n%s", text)
	}
}

// Two answers can look right and mean different things -- the login page's account
// and the account that owns the files -- so the flow hands the record a note.
func TestInputRecordsTheFlowsNote(t *testing.T) {
	u, out := line("liara\n")
	if _, err := u.Input(setup.Input{Key: "login", Prompt: "login name", Record: "web login"}); err != nil {
		t.Fatal(err)
	}
	if text := stripANSI(out.String()); !strings.Contains(text, "login name  liara  (web login)") {
		t.Fatalf("the record does not carry the note:\n%s", text)
	}
}

// The live report and the transcript are one table: nothing in a row changes but
// the two-column indent the form draws everything at.
func TestPathCheckIsTheSameTableAsTheTranscript(t *testing.T) {
	check := setup.PathCheck{Reports: []setup.PathReport{
		{
			Kind:  "data",
			Path:  "/srv/s5n/data",
			Link:  "/srv/data",
			Mount: setup.Mount{Major: 8, Minor: 2, Point: "/srv", FSType: "btrfs", Source: "/dev/sdb1"},
			Free:  900 * 1024 * 1024 * 1024,
		},
		{
			Kind:    "config",
			Path:    "/srv/s5n/config",
			Exists:  true,
			Owner:   "1000:1000",
			Mount:   setup.Mount{Major: 8, Minor: 41, Point: "/srv", FSType: "xfs", Source: "/dev/sdc1"},
			Free:    400 * 1024 * 1024 * 1024,
			Summary: "empty",
		},
	}}
	var out bytes.Buffer
	// Wide enough that neither renderer wraps: this is about the columns.
	u := New(Options{Out: &out, Width: 200})
	if err := u.ShowPathCheck(check); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(stripANSI(out.String()), "\n"), "\n")
	// The masthead, its blank line, then the report.
	var got []string
	for _, line := range lines {
		if strings.HasPrefix(line, "  where things live") || strings.HasPrefix(line, "  kind") || strings.HasPrefix(line, "  data") || strings.HasPrefix(line, "  config") || strings.HasPrefix(line, "          ") {
			got = append(got, strings.TrimPrefix(line, "  "))
		}
	}
	// The transcript's rows are two columns in of its flush-left heading; both
	// renderers put every row at the same offset.
	want := strings.Split(check.Text(), "\n")
	for i, line := range want {
		if strings.HasPrefix(line, "  ") {
			want[i] = strings.TrimPrefix(line, "  ")
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the live report is not the transcript's table:\n--- live ---\n%s\n--- transcript ---\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A flow that drew another section's header before handing over names its own on
// the first page: the setup questions are not the platform's.
func TestASectionNamesTheNextPage(t *testing.T) {
	var out bytes.Buffer
	r := NewReporter(ReporterOptions{Out: &out, Width: 80, NoColor: true})
	r.Phase("platform")
	u := r.Prompter()
	u.accessible = true
	u.in = strings.NewReader("box.example.com\n")
	u.Section("seedbox setup")
	u.Step(1, 4, "what domain will this box answer on?")
	if _, err := u.Input(setup.Input{Key: "gateway.host", Prompt: "domain"}); err != nil {
		t.Fatal(err)
	}
	r.Close()

	var heads []string
	for _, line := range strip(out.String()) {
		if strings.HasPrefix(line, "box · s5n · ") {
			heads = append(heads, line)
		}
	}
	if len(heads) < 2 || heads[len(heads)-1] != "box · s5n · seedbox setup" {
		t.Fatalf("the page is headed %v, want seedbox setup after the platform", heads)
	}
}

// The breadcrumb carries every answered step, the app list included: the page
// after the picker says which apps the rest of the answers are about.
func TestTheBreadcrumbCarriesTheAppList(t *testing.T) {
	var out bytes.Buffer
	u := New(Options{In: bytes.NewBufferString("1\n0\nalice\n"), Out: &out, Width: 100, NoColor: true})
	u.accessible = true
	u.Step(3, 4, "which apps should this box have")
	if _, err := u.MultiSelect(setup.MultiSelect{Key: "apps", Prompt: "which apps", Options: pickerApps}); err != nil {
		t.Fatal(err)
	}
	u.Step(4, 4, "who logs in to this box?")
	if _, err := u.Input(setup.Input{Key: "login.name", Prompt: "login"}); err != nil {
		t.Fatal(err)
	}
	if text := stripANSI(out.String()); !strings.Contains(text, "→ qbittorrent") {
		t.Fatalf("the breadcrumb does not carry the app list:\n%s", text)
	}
}

func TestPathCheckShowsTheDefaultTreeAndWhy(t *testing.T) {
	var out bytes.Buffer
	u := New(Options{Out: &out, Width: 60})
	err := u.ShowPathCheck(setup.PathCheck{
		Reports: []setup.PathReport{{
			Kind:  "data",
			Path:  "/home/s5n/alice/data",
			Mount: setup.Mount{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
			Free:  900 << 30,
		}},
		Default:    "/home/s5n/alice",
		DefaultWhy: "/home is its own filesystem and holds alice's home",
	})
	if err != nil {
		t.Fatal(err)
	}
	text := stripANSI(out.String())
	for _, want := range []string{"default /home/s5n/alice", "/home is its own filesystem"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the path block does not show %q:\n%s", want, text)
		}
	}
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if lipgloss.Width(line) > 60 {
			t.Fatalf("%d-column line in a 60-column report: %q", lipgloss.Width(line), line)
		}
	}
}
