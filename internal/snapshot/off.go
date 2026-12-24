package snapshot

import (
	"fmt"
	"path/filepath"
	"slices"
)

// OffName is the file beside the snapshots that says why box turned an app off (#576).
const OffName = "off.json"

var offFileRecord = boxFile{name: OffName, noun: "off"}

// Off is one instance box turned off because it couldn't start. No pod mounts the directory it
// is in, so an app can't write what box prints as root (#576).
type Off struct {
	Name    string   `json:"name"`
	Fact    string   `json:"fact"`
	Command string   `json:"command"`
	Log     []string `json:"log,omitempty"`
}

func (o Off) app() string { return o.Name }

type offFile struct {
	Off []Off `json:"off"`
}

// LoadOff reads the apps box turned off, in name order; none is no file (#576).
func LoadOff(configRoot string) ([]Off, error) {
	doc, ok, err := loadBoxFile[offFile](configRoot, offFileRecord)
	if err != nil || !ok {
		return nil, err
	}
	return checkedOff(configRoot, doc.Off)
}

// AddOff records apps box turned off, each in place of the record it had (#576).
func AddOff(configRoot string, off ...Off) error {
	have, err := LoadOff(configRoot)
	if err != nil {
		return err
	}
	for _, o := range off {
		have = withRecord(have, o)
	}
	return saveOff(configRoot, have)
}

// DropOff forgets the named instances, and writes nothing when it knows none of them (#576).
func DropOff(configRoot string, names ...string) error {
	have, err := LoadOff(configRoot)
	if err != nil {
		return err
	}
	kept := slices.DeleteFunc(slices.Clone(have), func(o Off) bool { return slices.Contains(names, o.Name) })
	if len(kept) == len(have) {
		return nil
	}
	return saveOff(configRoot, kept)
}

func saveOff(configRoot string, off []Off) error {
	checked, err := checkedOff(configRoot, off)
	if err != nil {
		return err
	}
	return saveBoxFile(configRoot, offFileRecord, offFile{Off: checked}, len(checked) == 0)
}

func checkedOff(configRoot string, off []Off) ([]Off, error) {
	checked, err := checkRecords(off, func(o Off) error {
		if err := checkApp(o.Name); err != nil {
			return fmt.Errorf("app %q: %w", o.Name, err)
		}
		return nil
	}, func(o Off) error { return fmt.Errorf("%s is off twice", o.Name) })
	if err != nil {
		return nil, fmt.Errorf("off %s: %w", filepath.Join(configRoot, boxDir, OffName), err)
	}
	return checked, nil
}
