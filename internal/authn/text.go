package authn

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// hidden characters are dropped from names and bios. They show nothing, and the
// ones that set the writing direction can turn around the text next to them. The
// joiners U+200C and U+200D stay, because Indian scripts and emoji need them.
var hidden = map[rune]bool{
	'\u00ad': true, '\u200b': true, '\u2060': true, '\ufeff': true, // soft hyphen, zero width
	'\u061c': true, '\u200e': true, '\u200f': true, // direction marks
	'\u202a': true, '\u202b': true, '\u202c': true, '\u202d': true, '\u202e': true, // embeddings, overrides
	'\u2066': true, '\u2067': true, '\u2068': true, '\u2069': true, // isolates
}

// blank characters show nothing, although Unicode calls them letters or symbols.
var blank = map[rune]bool{
	'\u115f': true, '\u1160': true, '\u3164': true, '\uffa0': true, // Hangul fillers
	'\u2800': true, // empty Braille pattern
}

var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")

// cleanLine returns text of one line as it is stored: in NFC, without hidden
// characters, and with one space for any run of spaces, tabs and line breaks.
func cleanLine(s string) string {
	return strings.Join(strings.Fields(cleanParagraph(s)), " ")
}

// cleanParagraph is cleanLine for longer text, which keeps its line breaks and
// spaces. Postgres refuses some of the control characters that it drops.
func cleanParagraph(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case hidden[r]:
			return -1
		case unicode.IsControl(r) && unicode.IsSpace(r): // such as a tab
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, lineBreaks.Replace(s))
	return norm.NFC.String(strings.TrimSpace(s))
}

// visible reports whether anything in s can be seen. Joiners and accents show
// nothing without a letter.
func visible(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return !blank[r] && !unicode.In(r, unicode.Z, unicode.M, unicode.Cc, unicode.Cf)
	})
}
