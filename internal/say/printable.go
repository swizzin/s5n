package say

import (
	"strings"
	"unicode"
)

// Printable drops what a terminal would act on from text someone else wrote
// (https://man7.org/linux/man-pages/man4/console_codes.4.html).
func Printable(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n':
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, "")))
}

// PrintableLines drops what a terminal would act on from text someone else wrote,
// keeping line breaks (https://man7.org/linux/man-pages/man4/console_codes.4.html).
func PrintableLines(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t' || r == '\r':
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(text, ""))
}
