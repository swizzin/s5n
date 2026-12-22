package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

const renovateFile = ".github/renovate.json"

func bumpCmd(args []string) error {
	if len(args) != 0 {
		usage()
	}
	config, err := os.ReadFile(renovateFile)
	if err != nil {
		return err
	}
	managers, err := parseManagers(config)
	if err != nil {
		return fmt.Errorf("%s: %w", renovateFile, err)
	}
	listed, err := exec.Command("git", "ls-files", "-z").Output()
	if err != nil {
		return fmt.Errorf("git ls-files: %w", err)
	}
	paths := strings.Split(strings.TrimSuffix(string(listed), "\x00"), "\x00")
	for i, m := range managers {
		moved := 0
		for _, path := range paths {
			if !m.manages(path) {
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			old, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out, n, err := m.bump(old)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if n == 0 {
				continue
			}
			moved += n
			if err := os.WriteFile(path, out, info.Mode().Perm()); err != nil {
				return err
			}
			fmt.Printf("%s: %d pins raised\n", path, n)
		}
		if moved == 0 {
			return fmt.Errorf("%s: customManagers[%d] matches no pin", renovateFile, i)
		}
	}
	return nil
}

type manager struct {
	files []*regexp.Regexp
	pins  []*regexp.Regexp
}

func parseManagers(config []byte) ([]manager, error) {
	var c struct {
		CustomManagers []struct {
			ManagerFilePatterns []string `json:"managerFilePatterns"`
			MatchStrings        []string `json:"matchStrings"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal(config, &c); err != nil {
		return nil, err
	}
	if len(c.CustomManagers) == 0 {
		return nil, fmt.Errorf("no customManagers")
	}
	var out []manager
	for _, cm := range c.CustomManagers {
		var m manager
		for _, p := range cm.ManagerFilePatterns {
			if len(p) < 2 || p[0] != '/' || p[len(p)-1] != '/' {
				return nil, fmt.Errorf("managerFilePatterns %q: only a /regex/ is supported", p)
			}
			re, err := regexp.Compile(p[1 : len(p)-1])
			if err != nil {
				return nil, err
			}
			m.files = append(m.files, re)
		}
		for _, s := range cm.MatchStrings {
			re, err := regexp.Compile(s)
			if err != nil {
				return nil, err
			}
			if re.SubexpIndex("currentValue") < 0 {
				return nil, fmt.Errorf("matchStrings %q: no currentValue group", s)
			}
			m.pins = append(m.pins, re)
		}
		out = append(out, m)
	}
	return out, nil
}

func (m manager) manages(path string) bool {
	for _, re := range m.files {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

func (m manager) bump(b []byte) ([]byte, int, error) {
	moved := 0
	for _, re := range m.pins {
		var out []byte
		last := 0
		value, digest := re.SubexpIndex("currentValue"), re.SubexpIndex("currentDigest")
		for _, loc := range re.FindAllSubmatchIndex(b, -1) {
			start, end := loc[2*value], loc[2*value+1]
			next, err := raise(string(b[start:end]))
			if err != nil {
				return nil, 0, err
			}
			out = append(append(out, b[last:start]...), next...)
			last = end
			if digest >= 0 {
				start, end = loc[2*digest], loc[2*digest+1]
				sum := sha256.Sum256(b[start:end])
				out = append(append(out, b[last:start]...), "sha256:"+hex.EncodeToString(sum[:])...)
				last = end
			}
			moved++
		}
		b = append(out, b[last:]...)
	}
	return b, moved, nil
}

var versionHead = regexp.MustCompile(`^(v?\d+)((?:\.\d+)+)`)

func raise(tag string) (string, error) {
	h := versionHead.FindStringSubmatch(tag)
	if h == nil {
		return tag, nil
	}
	next := h[1]
	for _, part := range strings.Split(h[2][1:], ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return "", fmt.Errorf("tag %q: %w", tag, err)
		}
		next += "." + strconv.Itoa(n+1)
	}
	return next + tag[len(h[0]):], nil
}
