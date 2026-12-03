package js

import (
	"math"
	"runtime"
	"testing"
	"unicode"
)

func TestIsSpace(t *testing.T) {
	// JavaScript's \s is the Zs category, the line terminators, tab,
	// vertical tab, form feed and U+FEFF.
	for r := rune(0); r <= 0xFFFF; r++ {
		want := unicode.Is(unicode.Zs, r) || r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' ||
			r == 0x2028 || r == 0x2029 || r == 0xFEFF
		if IsSpace(r) != want {
			t.Errorf("IsSpace(%U) = %v", r, !want)
		}
	}
	if got := Trim(string(rune(0xFEFF)) + " a b" + string(rune(0x3000)) + string(rune(0x85))); got != "a b"+string(rune(0x3000))+string(rune(0x85)) {
		t.Errorf("Trim: %q", got)
	}
}

func TestFormatNumber(t *testing.T) {
	a, b := 0.1, 0.2
	if got := FormatNumber(a + b); got != "0.30000000000000004" {
		t.Errorf("0.1+0.2: %s", got)
	}
	for n, want := range map[float64]string{
		0: "0", math.Copysign(0, -1): "0", 1: "1", -3: "-3", 1.5: "1.5",
		1e21: "1e+21", 1e20: "100000000000000000000", 1e-7: "1e-7", 0.000001: "0.000001",
		math.Inf(1): "Infinity", math.Inf(-1): "-Infinity", math.NaN(): "NaN",
	} {
		if got := FormatNumber(n); got != want {
			t.Errorf("FormatNumber(%v) = %s, want %s", n, got, want)
		}
	}
}

func TestStringifyString(t *testing.T) {
	ls, ps := string(rune(0x2028)), string(rune(0x2029))
	for s, want := range map[string]string{
		`a"b\c`:       `"a\"b\\c"`,
		"<&>":         `"<&>"`,
		"\n\t\x01":    `"\n\t\u0001"`,
		"x" + ls + ps: `"x` + ls + ps + `"`,
		"caf" + "é":   `"café"`,
	} {
		if got := StringifyString(s); got != want {
			t.Errorf("StringifyString(%q) = %s, want %s", s, got, want)
		}
	}
}

// TestExtnameMatchesNode compares with Node 24's path.posix.extname and
// path.win32.extname on the same input.
func TestExtnameMatchesNode(t *testing.T) {
	type c struct{ in, posix, win32 string }
	for _, c := range []c{
		{"b.glb", ".glb", ".glb"},
		{".glb", "", ""},
		{"..glb", ".glb", ".glb"},
		{"...glb", ".glb", ".glb"},
		{".a.b", ".b", ".b"},
		{"a.", ".", "."},
		{"a..", ".", "."},
		{"..", "", ""},
		{".", "", ""},
		{"", "", ""},
		{"b.tar.GLB", ".GLB", ".GLB"},
		{"b", "", ""},
		{"/a/.png", "", ""},
		{"/a/b.png/", ".png", ".png"},
		{"/a/b.png//", ".png", ".png"},
		{"/", "", ""},
		{`/a\.png`, ".png", ""},
		{`C:\d\.glb`, ".glb", ""},
		{`C:\d\x.glb`, ".glb", ".glb"},
		{"//tex/a.png", ".png", ".png"},
		{"//tex/a.png/", ".png", ".png"},
		{`\\srv\share\a.png`, ".png", ".png"},
		{`\\srv\share`, "", ""},
		{"C:.glb", ".glb", ""},
		{"C:a.glb", ".glb", ".glb"},
		{`c:\`, "", ""},
		{"C:", "", ""},
		{".png.png", ".png", ".png"},
		{`\\?\C:\a.png`, ".png", ".png"},
		{`\\?\C:\.png`, ".png", ""},
		{`\\?\UNC\srv\share\a.png`, ".png", ".png"},
		{`\\.\pipe\x`, `.\pipe\x`, ""},
		{"C:/a.b/", ".b", ".b"},
	} {
		want := c.posix
		if runtime.GOOS == "windows" {
			want = c.win32
		}
		if got := Extname(c.in); got != want {
			t.Errorf("Extname(%q) = %q, want %q", c.in, got, want)
		}
	}
}
