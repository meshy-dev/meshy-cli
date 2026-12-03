package objprint

import (
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/meshy-dev/meshy-cli/internal/js"
)

// The 0.x releases were written in JavaScript, and an OBJ or a flag value
// that two releases read differently would give two different models. These
// helpers reproduce the JavaScript rules this command depends on beyond
// those package js holds: how a line splits into tokens, which strings are
// numbers, and how toFixed prints one.

// trim is String.prototype.trim: a first line that starts with a byte
// order mark is trimmed, and U+0085 (next line) is not white space.
func trim(s string) string { return js.Trim(s) }

// fields is s.split(/\s+/) for an already trimmed, non-empty s.
func fields(s string) []string { return strings.FieldsFunc(s, js.IsSpace) }

// hasSpace reports whether /\s+/ matches somewhere in s.
func hasSpace(s string) bool { return strings.IndexFunc(s, js.IsSpace) >= 0 }

// keywordOf is the first whitespace-delimited token (the OBJ or MTL
// keyword) of an already trimmed line.
func keywordOf(t string) string {
	if i := strings.IndexFunc(t, js.IsSpace); i >= 0 {
		return t[:i]
	}
	return t
}

// isDecimal reports whether s matches /^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?$/,
// the numbers an OBJ coordinate may be written as (\d is ASCII only).
func isDecimal(s string) bool {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	intDigits := digits(s, i)
	i += intDigits
	if intDigits > 0 {
		if i < len(s) && s[i] == '.' {
			i++
			i += digits(s, i)
		}
	} else {
		if i >= len(s) || s[i] != '.' {
			return false
		}
		i++
		frac := digits(s, i)
		if frac == 0 {
			return false
		}
		i += frac
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		exp := digits(s, i)
		if exp == 0 {
			return false
		}
		i += exp
	}
	return i == len(s)
}

func digits(s string, i int) int {
	n := 0
	for i+n < len(s) && s[i+n] >= '0' && s[i+n] <= '9' {
		n++
	}
	return n
}

// parseDecimal is Number(s) for a string isDecimal accepted: correctly
// rounded, ±Inf past the largest double, and 0 (or -0) below the smallest.
func parseDecimal(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// parseCoord is a coordinate token as a finite number, or false.
func parseCoord(tok string) (float64, bool) {
	if !isDecimal(tok) {
		return 0, false
	}
	f := parseDecimal(tok)
	if math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

// ParseNumber reads a --height-mm value as 0.8.8 did: JavaScript's
// Number(raw), then a check that the result is finite. Number trims
// whitespace, reads an empty string as 0, takes a decimal with an optional
// sign and exponent, or an unsigned 0x, 0o or 0b integer, and anything else
// (including "Infinity") ends up not finite. ok is false for those.
func ParseNumber(raw string) (f float64, ok bool) {
	f = jsNumber(raw)
	return f, !math.IsInf(f, 0) && !math.IsNaN(f)
}

func jsNumber(raw string) float64 {
	s := trim(raw)
	if s == "" {
		return 0
	}
	if len(s) > 2 && s[0] == '0' {
		base := 0
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			return radixInteger(s[2:], base)
		}
	}
	if isDecimal(s) {
		return parseDecimal(s)
	}
	switch s {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	return math.NaN()
}

// radixInteger is the value of the digits of a 0x, 0o or 0b literal,
// rounded to the nearest double (ties to even) as JavaScript does, or NaN
// when a character is not a digit of the base.
func radixInteger(ds string, base int) float64 {
	for _, c := range ds {
		var d int
		switch {
		case c >= '0' && c <= '9':
			d = int(c - '0')
		case c >= 'a' && c <= 'z':
			d = int(c-'a') + 10
		case c >= 'A' && c <= 'Z':
			d = int(c-'A') + 10
		default:
			return math.NaN()
		}
		if d >= base {
			return math.NaN()
		}
	}
	n, ok := new(big.Int).SetString(ds, base)
	if !ok {
		return math.NaN()
	}
	f, _ := new(big.Float).SetInt(n).Float64()
	return f
}

// toFixed6 is JavaScript's n.toFixed(6). It differs from
// strconv.FormatFloat(n, 'f', 6, 64) in two ways: an exact tie rounds away
// from zero (the spec picks the larger n of the two candidates, after taking
// the sign off), where strconv rounds to even; and a magnitude of 1e21 or
// more is printed as String(n), in exponent form.
func toFixed6(n float64) string {
	if math.IsNaN(n) {
		return "NaN"
	}
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	if n >= 1e21 {
		return sign + js.FormatNumber(n)
	}
	// The exact binary value of n lies halfway between two multiples of
	// 1e-6 only when n·2·10⁶ is an odd integer; a double is a dyadic
	// rational, so that needs the 5⁶ to cancel, leaving n·128 an odd
	// integer. Those are printed with seven decimals (exactly, ending in 5)
	// and rounded up by hand.
	if y := n * 128; y == math.Trunc(y) && math.Mod(y, 2) == 1 {
		s := strconv.FormatFloat(n, 'f', 7, 64)
		return sign + incrementDecimal(s[:len(s)-1])
	}
	return sign + strconv.FormatFloat(n, 'f', 6, 64)
}

// incrementDecimal adds one unit in the last place to a non-negative
// decimal string, carrying through nines and the point.
func incrementDecimal(s string) string {
	b := []byte(s)
	for i := len(b) - 1; i >= 0; i-- {
		switch b[i] {
		case '.':
			continue
		case '9':
			b[i] = '0'
		default:
			b[i]++
			return string(b)
		}
	}
	return "1" + string(b)
}

// formatObjNumber prints a written coordinate: six fixed decimals with the
// trailing zeros trimmed, and never -0. The trim applies to whatever
// toFixed returned that contains a point, an exponent form included, as in
// 0.8.8.
func formatObjNumber(n float64) string {
	if n == 0 {
		return "0"
	}
	s := toFixed6(n)
	if strings.Contains(s, ".") {
		s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		return "0"
	}
	return s
}

// Number is a float64 in the result. It encodes as JSON.stringify does:
// -0 as 0, and NaN or an infinity (from an overflowing coordinate) as null.
type Number float64

// MarshalJSON implements json.Marshaler.
func (n Number) MarshalJSON() ([]byte, error) {
	f := float64(n)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return []byte("null"), nil
	}
	if f == 0 {
		return []byte("0"), nil
	}
	return json.Marshal(f)
}
