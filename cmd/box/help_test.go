package main

import (
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// rewriteScreens rewrites testdata/help from the screens box prints: go test ./cmd/box -run TestHelpScreens -update.
var rewriteScreens = flag.Bool("update", false, "rewrite testdata/help from the help box prints")

// helpChildEnv runs main in a re-executed test binary with the arguments it holds, so
// TestHelp reads each command's real --help: the flag set the command builds, not a copy.
const helpChildEnv = "BOX_HELP_CHILD_ARGS"

func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv(helpChildEnv); ok {
		os.Args = append([]string{"box"}, strings.Fields(args)...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runHelp runs box with args in a child and returns stdout, stderr and the exit code.
func runHelp(t *testing.T, args string) (string, string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), helpChildEnv+"="+args, "HOME="+t.TempDir(), "KUBECONFIG=/nonexistent", "TERM=dumb", "GORACE=atexit_sleep_ms=0")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("box %s: %v", args, err)
	}
	return stdout.String(), stderr.String(), code
}

// helpPages is every command's page, by the words that show it: the list the
// command table and the outputs are checked against.
var helpPages = map[string]helpPage{
	"bootstrap":        bootstrapHelp,
	"configure":        configureHelp,
	"enable-ipv6":      enableIPv6Help,
	"chpasswd":         chpasswdHelp,
	"apply":            applyHelp,
	"update":           updateHelp,
	"status":           statusHelp,
	"logs":             logsHelp,
	"rollback":         rollbackHelp,
	"pin":              pinHelp,
	"unpin":            unpinHelp,
	"preset":           presetHelp,
	"shell":            shellHelp,
	"install":          installHelp,
	"remove":           removeHelp,
	"allow":            allowHelp,
	"disallow":         disallowHelp,
	"migrate discover": migrateDiscoverHelp,
	"migrate cutover":  migrateCutoverHelp,
	"migrate apply":    migrateApplyHelp,
}

func TestHelp(t *testing.T) {
	for command, page := range helpPages {
		t.Run(command, func(t *testing.T) {
			out, errOut, code := runHelp(t, command+" -h")
			if code != 0 {
				t.Fatalf("box %s -h exited %d; stderr:\n%s", command, code, errOut)
			}
			if errOut != "" {
				t.Fatalf("box %s -h wrote to stderr:\n%s", command, errOut)
			}
			for _, bad := range []string{"Unlisted:", "(not a flag of this command)"} {
				if strings.Contains(out, bad) {
					t.Errorf("box %s -h: every flag is placed on its page, and every placed flag is the command's; found %q:\n%s", command, bad, out)
				}
			}
			if !strings.HasPrefix(out, page.summary[:20]) || !strings.Contains(out, "\nDocs: "+docsSite) {
				t.Errorf("box %s -h does not open with its summary and end with its docs link:\n%s", command, out)
			}
			for _, line := range strings.Split(out, "\n") {
				if len(line) > helpWidth {
					t.Errorf("box %s -h: a line is wider than %d: %q", command, helpWidth, line)
				}
			}
		})
	}
}

// helpScreens is every help screen and the file under testdata/help that holds it, so a
// change to help shows its text in the diff.
var helpScreens = []struct{ args, file string }{
	{"help", "box.txt"},
	{"bootstrap -h", "bootstrap.txt"},
	{"configure -h", "configure.txt"},
	{"enable-ipv6 -h", "enable-ipv6.txt"},
	{"chpasswd -h", "chpasswd.txt"},
	{"apply -h", "apply.txt"},
	{"update -h", "update.txt"},
	{"status -h", "status.txt"},
	{"logs -h", "logs.txt"},
	{"rollback -h", "rollback.txt"},
	{"pin -h", "pin.txt"},
	{"unpin -h", "unpin.txt"},
	{"preset -h", "preset.txt"},
	{"shell -h", "shell.txt"},
	{"install -h", "install.txt"},
	{"remove -h", "remove.txt"},
	{"allow -h", "allow.txt"},
	{"disallow -h", "disallow.txt"},
	{"migrate --help", "migrate.txt"},
	{"migrate discover -h", "migrate-discover.txt"},
	{"migrate cutover -h", "migrate-cutover.txt"},
	{"migrate apply -h", "migrate-apply.txt"},
}

func TestHelpScreens(t *testing.T) {
	dir := filepath.Join("testdata", "help")
	named := map[string]bool{}
	for _, s := range helpScreens {
		named[s.file] = true
		t.Run(s.file, func(t *testing.T) {
			out, errOut, code := runHelp(t, s.args)
			if code != 0 || errOut != "" {
				t.Fatalf("box %s exited %d; stderr:\n%s", s.args, code, errOut)
			}
			path := filepath.Join(dir, s.file)
			if *rewriteScreens {
				if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (write it with -update)", err)
			}
			if out != string(want) {
				t.Errorf("box %s does not match %s; rewrite it with -update.\ngot:\n%s", s.args, path, out)
			}
		})
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !named[e.Name()] {
			t.Errorf("%s is no screen in helpScreens: remove it", filepath.Join(dir, e.Name()))
		}
	}
}

// TestHelpGoldenWidth checks every golden screen fits box's 80-column rule, including
// the root screen and migrate's command list that TestHelp does not run.
func TestHelpGoldenWidth(t *testing.T) {
	dir := filepath.Join("testdata", "help")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".txt") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(raw), "\n") {
			if len(line) > helpWidth {
				t.Errorf("%s:%d: %d columns, want at most %d: %q", path, i+1, len(line), helpWidth, line)
			}
		}
	}
}

// Every flag that takes a value names it, so the help shows how to pass it.
func TestHelpFlagArgs(t *testing.T) {
	for _, page := range []helpPage{bootstrapHelp, configureHelp, applyHelp, updateHelp, statusHelp, logsHelp, rollbackHelp, presetHelp, migrateDiscoverHelp, migrateCutoverHelp, migrateApplyHelp} {
		for _, g := range page.groups {
			for _, name := range g.flags {
				if _, ok := flagArgs[name]; ok {
					continue
				}
				if !switchFlags[name] {
					t.Errorf("--%s has no placeholder in flagArgs and is not a switch", name)
				}
			}
		}
	}
}

// switchFlags are the flags that take no value.
var switchFlags = map[string]bool{
	"yes": true, "plain": true, "dry-run": true, "check": true, "retry": true, "hold-box": true,
	"rollback-box": true, "timer": true, "pin": true, "rehearsal": true, "minimal": true,
	"follow": true, "previous": true,
	"undo":         true,
	"plex-minimal": true,
	"details":      true, "yolo": true, "replace-cluster": true, "no-prior-discover": true,
	"export": true, "trust-network-policy": true, "rollback": true,
}

func TestHelpEntryPoints(t *testing.T) {
	cases := []struct {
		args   string
		code   int
		stdout string // a line the right stream must hold
		stderr string
	}{
		{"", 2, "", "Manage an s5n seedbox."},
		{"help", 0, "Manage an s5n seedbox.", ""},
		{"--help", 0, "Manage an s5n seedbox.", ""},
		{"-h", 0, "Manage an s5n seedbox.", ""},
		{"help rollback", 0, "box rollback <app> [flags]", ""},
		{"init -h", 0, "sudo box configure [flags]", ""},
		{"help init", 0, "sudo box configure [flags]", ""},
		{"nope", 2, "", `✗ no command "nope"`},
		{"migrate", 2, "", "box migrate <command> [flags]"},
		{"migrate --help", 0, "box migrate <command> [flags]", ""},
		{"migrate help cutover", 0, "sudo box migrate cutover [flags]", ""},
		{"rollback --nope", 2, "", "box rollback <app> [flags]"},
	}
	for _, tc := range cases {
		t.Run(tc.args, func(t *testing.T) {
			out, errOut, code := runHelp(t, tc.args)
			if code != tc.code {
				t.Fatalf("box %s exited %d, want %d\nstdout:\n%s\nstderr:\n%s", tc.args, code, tc.code, out, errOut)
			}
			if tc.stdout != "" && !strings.Contains(out, tc.stdout) {
				t.Errorf("box %s: stdout lacks %q:\n%s", tc.args, tc.stdout, out)
			}
			if tc.stderr != "" && !strings.Contains(errOut, tc.stderr) {
				t.Errorf("box %s: stderr lacks %q:\n%s", tc.args, tc.stderr, errOut)
			}
		})
	}
}
