package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCites(t *testing.T) {
	for text, want := range map[string]bool{
		"// see https://go.dev/issue/1":                            true,
		"// ServarrAuth.cs:22-24 at v4.0.0.5292 reads it":          true,
		"// the log starts late (testing.go:2766 in\n// go1.27.4)": true,
		"// hold.go:40 at\n// v1.2.3":                              true,
		"// Fixes #419":                                            true,
		"// swizzin/bento#12 needs it":                             true,
		"// RFC 9110 allows it":                                    true,
		"// session.cpp:610,613 at release-5.3.1":                  true,
		"// app@release-5.3.0:src/base/profile.cpp:77-105":         true,
		"// k8s.io/kubectl v0.37.2 pkg/cmd/cmd.go:92 sets it":      true,
		"// zpl_super.c:311 at zfs-2.2.0":                          true,
		"// main.py:12 at 1a2b3c4d":                                true,
		"// klog/v2 klog.go:797":                                   false,
		"// load reads the file":                                   false,
		"// see config.go:40":                                      false,
		"// new at v1.2.3":                                         false,
		"// the # of apps":                                         false,
		"// the first of them, item#0":                             false,
	} {
		if got := cites(text); got != want {
			t.Errorf("cites(%q) = %v, want %v", text, got, want)
		}
	}
}

const kept = `//go:build linux

// Package a is documented.
package a

import _ "embed"

//go:embed a.txt
var b []byte //nolint:unused // the linter is wrong

// Load follows testing.go:2766 at go1.27.4.
func Load() {}

// Deprecated: use Load.
func Old() {}
`

func TestStripKeepsWhatIsAllowed(t *testing.T) {
	out, n, err := strip("a.go", []byte(kept))
	if err != nil || n != 0 || string(out) != kept {
		t.Errorf("strip removed %d comments, %v:\n%s", n, err, out)
	}
}

func TestStripRemovesComments(t *testing.T) {
	src := `package a

// T is a type.
type T struct {
	// A is a field.
	A int // trailing
	LongName string // another
}

// F is a func
//
//go:noinline
func F(a /* inline */ int) string {
	// alone

	return "// not a comment" /* tail
	of two lines */
}
`
	want := `package a

type T struct {
	A        int
	LongName string
}

//go:noinline
func F(a int) string {

	return "// not a comment"
}
`
	out, _, err := strip("a.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestSameCodeSeesAChange(t *testing.T) {
	a := "package a\n\n//go:noinline\nfunc F() { x := 1; _ = x; }\n"
	for name, b := range map[string]string{
		"a token":     strings.Replace(a, "1", "2", 1),
		"a directive": strings.Replace(a, "//go:noinline\n", "", 1),
	} {
		if sameCode("a.go", []byte(a), []byte(b)) == nil {
			t.Errorf("%s changed and sameCode passed it", name)
		}
	}
	if err := sameCode("a.go", []byte(a), []byte("package a\n\n// F\n//\n//go:noinline\nfunc F() {\n\tx := 1\n\t_ = x\n}\n")); err != nil {
		t.Error(err)
	}
}

func TestCheckReadsOnlyNewComments(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "")
			_ = os.Unsetenv(name)
		}
	}
	run := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const old = "package a\n\n// F has an old comment\n// of two lines.\nfunc F() {}\n"
	run("init", "-q", "-b", "develop")
	write("a.go", old)
	run("add", ".")
	run("commit", "-qm", "base")
	run("checkout", "-qb", "work")
	for _, c := range []struct {
		name, a, b string
		fails      bool
	}{
		{"a new comment", old + "\n// G is new.\nfunc G() {}\n", "", true},
		{"a new trailing comment", old + "\nvar x = 1 // one\n", "", true},
		{"a new comment that cites", old + "\n// G is new (#419).\nfunc G() {}\n", "", false},
		{"an old comment edited", strings.Replace(old, "of two", "in two", 1), "", false},
		{"every line of an old comment reworded", strings.NewReplacer("F has an old comment", "F was reworded", "of two lines", "on both lines").Replace(old), "", false},
		{"an old comment reworded beside a new one", strings.Replace(old, "// F has an old comment\n// of two lines.\nfunc F() {}\n", "// F was reworded.\nfunc F() {\n\t// new\n}\n", 1), "", true},
		{"an old comment moved and reworded", "package a\n", "package a\n\n// F has one old comment\n// of two lines.\nfunc F() {}\n", false},
		{"a new comment beside a moved one", "package a\n", old + "\n// G opens the file.\nfunc G() {}\n", true},
		{"a new comment in a test", old, "package a\n\n// TestF is new.\nfunc TestF() {}\n", true},
		{"a new block comment", old + "\n/* G is new,\nin two lines. */\nfunc G() {}\n", "", true},
		{"a generated file", old, "// Code generated by x. DO NOT EDIT.\n\npackage a\n\n// G is new.\nfunc G() {}\n", false},
		{"a build tag and a package doc", old, "//go:build linux\n\n// Package a is new.\npackage a\n", false},
		{"a nolint reason", old + "\nvar x = 1 //nolint:unused // the linter is wrong\n", "", false},
		{"a cgo preamble", old, "package a\n\n// int x;\nimport \"C\"\n", false},
		{"a cgo preamble in a group", old, "package a\n\nimport (\n\t// int x;\n\t\"C\"\n)\n", false},
		{"an example's output", old, "package a\n\nfunc ExampleF() {\n\tF()\n\t// Output:\n\t// one\n}\n", false},
		{"an old comment moved", "package a\n", strings.Replace(old, "package a\n", "package a\n\nvar y = 1\n", 1), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			run("reset", "-q", "--hard", "develop")
			write("a.go", c.a)
			if c.b != "" {
				write("b_test.go", c.b)
			}
			run("add", ".")
			run("commit", "-qm", "work")
			if err := checkCmd("develop"); (err != nil) != c.fails {
				t.Errorf("checkCmd = %v, want a failure: %v", err, c.fails)
			}
		})
	}
	t.Run("no merge base", func(t *testing.T) {
		run("checkout", "-q", "--orphan", "alone")
		run("commit", "-qm", "alone")
		if err := checkCmd("develop"); err == nil || !strings.Contains(err.Error(), "no merge base with develop") {
			t.Errorf("checkCmd = %v", err)
		}
	})
}
