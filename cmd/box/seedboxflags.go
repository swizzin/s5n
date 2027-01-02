package main

import (
	"flag"

	"github.com/swizzin/s5n/internal/seedbox"
)

type translatedPath struct {
	target *string
}

func (p *translatedPath) String() string {
	if p == nil || p.target == nil {
		return ""
	}
	return *p.target
}

func (p *translatedPath) Set(value string) error {
	*p.target = seedbox.TranslatePath(value)
	return nil
}

func addGrantFlag(fs *flag.FlagSet) *string {
	grant := seedbox.DefaultFiles().Grant
	out := new(string)
	*out = grant
	fs.Var(&translatedPath{target: out}, "grant", "the grant file (default: "+grant+")")
	return out
}

func addValuesFlag(fs *flag.FlagSet) *string {
	values := seedbox.DefaultFiles().Values
	out := new(string)
	*out = values
	fs.Var(&translatedPath{target: out}, "values", valuesUsage)
	return out
}
