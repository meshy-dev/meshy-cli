package objprint

import (
	"math"
	"math/rand/v2"
	"strconv"
	"testing"
)

func TestFormatObjNumber(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want string
	}{
		{0, "0"},
		{math.Copysign(0, -1), "0"},
		{1, "1"},
		{-2.5, "-2.5"},
		{0.1, "0.1"},
		{1234.5678901, "1234.56789"},
		// Exact ties round away from zero; strconv would round these to
		// even (0.007812, 0.039062).
		{0.0078125, "0.007813"},
		{-0.0078125, "-0.007813"},
		{0.0390625, "0.039063"},
		{1.0078125, "1.007813"},
		{-3.9921875, "-3.992188"},
		// Not ties: 5e-7 is a little below half of 1e-6 as a double.
		{5e-7, "0"},
		{-1e-9, "0"},
		{0.0000015, "0.000002"},
		// At 1e21 toFixed prints String(n), and the trailing-zero trim
		// still applies when that contains a point, as in 0.8.8.
		{1e21, "1e+21"},
		{1.5e30, "1.5e+3"},
		{-1.5e30, "-1.5e+3"},
		{1.25e22, "1.25e+22"},
		{math.Inf(1), "Infinity"},
		{math.Inf(-1), "-Infinity"},
		{math.NaN(), "NaN"},
	} {
		if got := formatObjNumber(c.in); got != c.want {
			t.Errorf("formatObjNumber(%v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Away from ties, toFixed and strconv agree, so only the tie rule needs the
// hand-written path.
func TestToFixed6AgreesWithStrconvOffTies(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 100000 {
		x := (r.Float64() - 0.5) * math.Pow(10, float64(r.IntN(12)-4))
		if y := math.Abs(x) * 128; y == math.Trunc(y) {
			continue
		}
		want := strconv.FormatFloat(x, 'f', 6, 64)
		if got := toFixed6(x); got != want {
			t.Fatalf("toFixed6(%v) = %q, want %q", x, got, want)
		}
	}
	for j := 1; j < 1<<12; j += 2 {
		x := float64(j) / 128
		s := strconv.FormatFloat(x, 'f', 7, 64)
		if s[len(s)-1] != '5' {
			t.Fatalf("%v is not a tie: %s", x, s)
		}
		up := strconv.FormatFloat(x+1e-9, 'f', 6, 64)
		if got := toFixed6(x); got != up {
			t.Fatalf("toFixed6(%v) = %q, want %q", x, got, up)
		}
	}
}

func TestParseNumber(t *testing.T) {
	for _, c := range []struct {
		in   string
		want float64
		ok   bool
	}{
		{"75", 75, true},
		{" 12 ", 12, true},
		{"\t1.5\n", 1.5, true},
		{"\ufeff5", 5, true},
		{"", 0, true},
		{"   ", 0, true},
		{".5", 0.5, true},
		{"5.", 5, true},
		{"+.5e1", 5, true},
		{"-3", -3, true},
		{"1e-400", 0, true},
		{"0x10", 16, true},
		{"0X1f", 31, true},
		{"0o17", 15, true},
		{"0b11", 3, true},
		{"010", 10, true},
		// 2^53 + 1 rounds to even.
		{"0x20000000000001", 1 << 53, true},
		{"\u00855", 0, false}, // U+0085 is not whitespace to JavaScript
		{"-0x10", 0, false},
		{"0x", 0, false},
		{"0x1g", 0, false},
		{"0b2", 0, false},
		{"1_0", 0, false},
		{"abc", 0, false},
		{"1e400", 0, false},
		{"Infinity", 0, false},
		{"-Infinity", 0, false},
		{"infinity", 0, false},
		{"NaN", 0, false},
		{"0x1p3", 0, false},
	} {
		got, ok := ParseNumber(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("ParseNumber(%q) = %v, %v; want %v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	if f, _ := ParseNumber("-0"); !math.Signbit(f) {
		t.Errorf("ParseNumber(-0) lost its sign")
	}
}

func TestWhitespaceIsJavaScripts(t *testing.T) {
	if got := trim("\ufeff\u00a0v 1\u3000"); got != "v 1" {
		t.Errorf("trim = %q", got)
	}
	if got := trim("\u0085v\u0085"); got != "\u0085v\u0085" {
		t.Errorf("trim took U+0085: %q", got)
	}
	if got := keywordOf("v\u00a01 2"); got != "v" {
		t.Errorf("keywordOf = %q", got)
	}
	if got := keywordOf("v\u00851 2"); got != "v\u00851" {
		t.Errorf("keywordOf = %q", got)
	}
}

func TestIsDecimal(t *testing.T) {
	for s, want := range map[string]bool{
		"1": true, "-1": true, "+1.": true, ".5": true, "1.5e-3": true, "1E+3": true, "1.e5": true,
		"": false, ".": false, "-": false, "1e": false, "e5": false, ".e5": false, "1.5.": false,
		"0x10": false, "1_0": false, "inf": false, " 1": false, "١": false,
	} {
		if got := isDecimal(s); got != want {
			t.Errorf("isDecimal(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestNegateToken(t *testing.T) {
	for in, want := range map[string]string{
		"1": "-1", "-1.50": "1.50", "+2": "-2", "0": "0", "-0": "0", "0.0e5": "0", "1e-400": "0", ".5": "-.5",
	} {
		if got := negateToken(in); got != want {
			t.Errorf("negateToken(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNumberJSON(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want string
	}{
		{math.Copysign(0, -1), "0"},
		{1.5, "1.5"},
		{1e21, "1e+21"},
		{1e-7, "1e-7"},
		{math.NaN(), "null"},
		{math.Inf(1), "null"},
	} {
		b, err := Number(c.in).MarshalJSON()
		if err != nil || string(b) != c.want {
			t.Errorf("Number(%v) = %s, %v; want %s", c.in, b, err, c.want)
		}
	}
}
