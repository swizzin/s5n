package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

func olderCmd(args []string) error {
	fs := flag.NewFlagSet("older", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	exclude := fs.String("exclude", "", "the tag being released, left out of the lookup")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("older takes --exclude, no positional arguments")
	}
	p := planner{root: "."}
	tag, err := p.previousTag(tagPrefix, strings.TrimSpace(*exclude))
	if err != nil {
		return err
	}
	if tag == "" {
		fmt.Fprintln(os.Stderr, "no previous stable s5n-v* tag to compare with")
		return nil
	}
	older, err := p.olderThan(tag)
	if err != nil {
		return err
	}
	if len(older) > 0 {
		return fmt.Errorf("older than %s, so updating would downgrade them: %s", tag, strings.Join(older, ", "))
	}
	fmt.Printf("no app image or platform pin is older than %s\n", tag)
	return nil
}

func (p planner) olderThan(tag string) ([]string, error) {
	files, err := p.releaseFiles(tag)
	if err != nil {
		return nil, err
	}
	oldApps, err := parseVariants(files[0])
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", variantsFile, tag, err)
	}
	newApps, err := parseVariants(files[1])
	if err != nil {
		return nil, fmt.Errorf("%s at HEAD: %w", variantsFile, err)
	}
	oldPins, err := parsePins(files[2])
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", platformFile, tag, err)
	}
	newPins, err := parsePins(files[3])
	if err != nil {
		return nil, fmt.Errorf("%s at HEAD: %w", platformFile, err)
	}
	return append(olderImages(oldApps, newApps), olderPins(oldPins, newPins)...), nil
}

func olderImages(oldApps, newApps map[string]map[string]variant) []string {
	var older []string
	for _, key := range unionKeys(oldApps, newApps) {
		oldV, inOld := oldApps[key.app][key.name]
		newV, inNew := newApps[key.app][key.name]
		if inOld && inNew && oldV.Repository == newV.Repository && olderVersion(oldV.Tag, newV.Tag) {
			older = append(older, key.display()+" "+oldV.Tag+" -> "+newV.Tag)
		}
	}
	return older
}

func olderPins(oldPins, newPins map[string]string) []string {
	var older []string
	for _, key := range sortedKeys(oldPins, newPins) {
		oldV, newV := pinVersion(oldPins[key]), pinVersion(newPins[key])
		if !isK0sSumKey(key) && olderVersion(oldV, newV) {
			older = append(older, key+" "+oldV+" -> "+newV)
		}
	}
	return older
}

func olderVersion(oldV, newV string) bool {
	oldParts, newParts := numericParts(oldV), numericParts(newV)
	if len(oldParts) == 0 || len(newParts) == 0 {
		return false
	}
	if c := compareParts(newParts, oldParts); c != 0 {
		return c < 0
	}
	return k0sRespin(newV) < k0sRespin(oldV)
}

func k0sRespin(v string) int {
	_, respin, _ := strings.Cut(v, "+k0s.")
	n, err := strconv.Atoi(respin)
	if err != nil {
		return 0
	}
	return n
}
