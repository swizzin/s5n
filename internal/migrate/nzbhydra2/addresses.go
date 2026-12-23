package nzbhydra2

import (
	"bytes"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/nzhconf"
)

type address struct {
	Name string    `yaml:"name"`
	Host yaml.Node `yaml:"host"`
	URL  yaml.Node `yaml:"url"`
	Self yaml.Node `yaml:"nzbhydraHost"`
}

func moveAddresses(in rewrite.Input, raw []byte) ([]byte, []rewrite.Change, []rewrite.Left, error) {
	var file struct {
		Indexers    []address `yaml:"indexers"`
		Downloading struct {
			Downloaders []address `yaml:"downloaders"`
		} `yaml:"downloading"`
		External struct {
			Tools []address `yaml:"externalTools"`
		} `yaml:"externalTools"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, nil, nil, fmt.Errorf("read %s: %w", configName, err)
	}
	lines := bytes.Split(raw, []byte("\n"))
	var changes []rewrite.Change
	var left []rewrite.Left
	move := func(list []address, kind, where string, node func(*address) *yaml.Node, resolve func(string) (string, bool)) error {
		count := 0
		for i := range list {
			n := node(&list[i])
			what := fmt.Sprintf("the %s %q", kind, list[i].Name)
			stored, hidden, err := nzhconf.Reveal(n.Value)
			if err != nil {
				left = append(left, rewrite.Left{File: configName, Where: where, What: "the address of " + what, Why: "box can't read it",
					Detail: "box can't read the address of " + what + ", so it may not work. Check its address in NZBHydra2"})
				continue
			}
			moved, ok := resolve(stored)
			if !ok {
				if l, stranded := in.Stranded(configName, where, what, stored, "NZBHydra2"); stranded {
					left = append(left, l)
				}
			}
			if !ok || moved == stored {
				continue
			}
			if hidden {
				if moved, err = nzhconf.Hide(moved); err != nil {
					return fmt.Errorf("%s: %w", where, err)
				}
			}
			if err := setScalar(lines, n, moved); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
			count++
		}
		if count > 0 {
			changes = append(changes, rewrite.Change{File: configName, Where: where, What: "host", Count: count})
		}
		return nil
	}
	host := func(a *address) *yaml.Node { return &a.Host }
	app := func(stored string) (string, bool) { return appAddress(in, stored) }
	for _, f := range []struct {
		list        []address
		kind, where string
		node        func(*address) *yaml.Node
		resolve     func(string) (string, bool)
	}{
		{file.Indexers, "indexer", "indexers.host", host, in.Feed},
		{file.Downloading.Downloaders, "downloader", "downloading.downloaders.url", func(a *address) *yaml.Node { return &a.URL }, app},
		{file.External.Tools, "external tool", "externalTools.host", host, app},
		{file.External.Tools, "external tool", "externalTools.nzbhydraHost", func(a *address) *yaml.Node { return &a.Self }, app},
	} {
		if err := move(f.list, f.kind, f.where, f.node, f.resolve); err != nil {
			return nil, nil, nil, err
		}
	}
	return bytes.Join(lines, []byte("\n")), changes, left, nil
}

func appAddress(in rewrite.Input, stored string) (moved string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(stored))
	if err != nil || u.Hostname() == "" {
		return "", false
	}
	res := in.ResolveURL(u)
	if res.Verdict != plan.Rewrite {
		return "", false
	}
	end, known := in.Targets[res.App]
	if !known {
		return "", false
	}
	to, err := url.Parse(end.URL())
	if err != nil {
		return "", false
	}
	to.User = u.User
	if strings.HasSuffix(u.Path, "/") {
		to.Path += "/"
	}
	return to.String(), true
}

func setScalar(lines [][]byte, n *yaml.Node, value string) error {
	line := lines[n.Line-1]
	var stored string
	if err := yaml.Unmarshal(line[n.Column-1:], &stored); err != nil || stored != n.Value {
		return fmt.Errorf("line %d is not one value on one line", n.Line)
	}
	end := ""
	if bytes.HasSuffix(line, []byte("\r")) {
		end = "\r"
	}
	lines[n.Line-1] = append(line[:n.Column-1:n.Column-1], strconv.Quote(value)+end...)
	return nil
}
