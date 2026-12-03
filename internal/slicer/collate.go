package slicer

import (
	"cmp"
	"strings"
	"unicode"
)

// compareNatural orders two directory names the way 0.8.8 ordered versioned
// installs, with JavaScript's a.localeCompare(b, "en", {numeric: true}):
// ICU collation in which a run of digits compares by its numeric value
// ("Creality Print 10.0" after "Creality Print 9.1"). It reproduces that
// order for ASCII names, which is what Program Files holds for the
// registered slicers:
//
//   - At the first level, letters compare without case; whitespace and
//     punctuation come before digits, digits before letters, in ICU's root
//     order; digit runs compare by value, leading zeros ignored; a name that
//     is a prefix of the other comes first.
//   - When that is a tie, lowercase comes before uppercase at the first
//     letter that differs in case.
//   - Otherwise the names are equal (0), as "5.01" and "5.1" are to ICU.
//
// Other characters sort after ASCII letters by their lowercase code point,
// an approximation of ICU's order for them.
func compareNatural(a, b string) int {
	ea, eb := collationElements(a), collationElements(b)
	for i := 0; i < len(ea) && i < len(eb); i++ {
		x, y := ea[i], eb[i]
		if c := cmp.Compare(x.primary, y.primary); c != 0 {
			return c
		}
		if c := cmp.Compare(len(x.digits), len(y.digits)); c != 0 {
			return c
		}
		if c := strings.Compare(x.digits, y.digits); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(len(ea), len(eb)); c != 0 {
		return c
	}
	for i := range ea {
		if ea[i].upper != eb[i].upper {
			if ea[i].upper {
				return 1
			}
			return -1
		}
	}
	return 0
}

// rootPunctuation is the space and the ASCII punctuation and symbols in ICU's
// root collation order, all of which sort before digits.
const rootPunctuation = " _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$"

// Primary weight bands: control characters below the punctuation band,
// then digits, then letters, then everything else.
const (
	punctuationBand = 0x100
	digitBand       = 0x200
	letterBand      = 0x300
	otherBand       = 0x400
)

// collationElement is one character, or one run of digits, of a name.
type collationElement struct {
	primary int
	// digits is a digit run without its leading zeros.
	digits string
	upper  bool
}

func collationElements(s string) []collationElement {
	runes := []rune(s)
	out := make([]collationElement, 0, len(runes))
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r >= '0' && r <= '9':
			j := i
			for j < len(runes) && runes[j] >= '0' && runes[j] <= '9' {
				j++
			}
			out = append(out, collationElement{primary: digitBand, digits: strings.TrimLeft(string(runes[i:j]), "0")})
			i = j - 1
		case r >= 'a' && r <= 'z':
			out = append(out, collationElement{primary: letterBand + int(r-'a')})
		case r >= 'A' && r <= 'Z':
			out = append(out, collationElement{primary: letterBand + int(r-'A'), upper: true})
		case strings.ContainsRune(rootPunctuation, r):
			out = append(out, collationElement{primary: punctuationBand + strings.IndexRune(rootPunctuation, r)})
		case r < ' ':
			out = append(out, collationElement{primary: int(r)})
		default:
			lower := unicode.ToLower(r)
			out = append(out, collationElement{primary: otherBand + int(lower), upper: lower != r})
		}
	}
	return out
}
