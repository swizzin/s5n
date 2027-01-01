package main

import (
	"flag"

	"github.com/swizzin/s5n/internal/seedbox"
)

func addGrantFlag(fs *flag.FlagSet) *string {
	grant := seedbox.DefaultFiles().Grant
	return fs.String("grant", grant, "the grant file (default: "+grant+")")
}

func addValuesFlag(fs *flag.FlagSet) *string {
	return fs.String("values", seedbox.DefaultFiles().Values, valuesUsage)
}
