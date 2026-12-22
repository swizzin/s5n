// Command comments keeps Go comments to the ones that cite a source. check fails when a
// change adds a comment that cites nothing; strip removes those already in the tree and
// refuses a file whose code would change with them.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	var err error
	switch args := os.Args[1:]; {
	case len(args) == 2 && args[0] == "check":
		err = checkCmd(args[1])
	case len(args) >= 2 && args[0] == "strip":
		err = stripCmd(args[1:])
	default:
		fmt.Fprintln(os.Stderr, "usage: comments check <base> | comments strip <path>...")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func git(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}

func checkCmd(base string) error {
	mergeBase, err := git("merge-base", base, "HEAD")
	if err != nil {
		return fmt.Errorf("no merge base with %s: fetch it with its whole history, or rebase onto it (%w)", base, err)
	}
	diff, err := git("diff", "--unified=0", "--no-color", "--no-ext-diff", "--find-renames",
		"--src-prefix=a/", "--dst-prefix=b/", strings.TrimSpace(mergeBase), "HEAD", "--", "*.go")
	if err != nil {
		return err
	}
	c := parseDiff(diff)
	bad := 0
	for _, path := range c.added.paths() {
		src, err := git("show", "HEAD:"+path)
		if err != nil {
			return err
		}
		found, err := c.uncited(path, []byte(src))
		if err != nil {
			return err
		}
		for _, f := range found {
			fmt.Printf("::error file=%s,line=%d::this comment cites no source. Delete it, or cite one: a URL, file:line at a version, or #issue\n", path, f.line)
			fmt.Printf("%s:%d: %s\n", path, f.line, f.first)
		}
		bad += len(found)
	}
	if bad > 0 {
		return fmt.Errorf("%d new comments cite no source", bad)
	}
	return nil
}

func stripCmd(roots []string) error {
	list, err := git(append([]string{"ls-files", "-z", "--"}, roots...)...)
	if err != nil {
		return err
	}
	removed := 0
	for _, path := range strings.Split(strings.TrimSuffix(list, "\x00"), "\x00") {
		if !strings.HasSuffix(path, ".go") {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out, n, err := strip(path, src)
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		if err := os.WriteFile(path, out, info.Mode().Perm()); err != nil {
			return err
		}
		removed += n
	}
	fmt.Printf("removed %d comments; every changed file holds the same code\n", removed)
	return nil
}
