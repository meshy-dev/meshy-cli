// Package js holds the JavaScript rules the ports of meshy-cli 0.8.8's
// local commands keep, so the same input reads and prints the same in both
// releases: which characters trim removes, how String(n) spells a number,
// how JSON.stringify spells a string and where path.extname finds an
// extension.
package js

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"strings"
)

// Extname is Node's path.extname on this platform (path.win32 on Windows):
// the last element of path, trailing separators skipped, from its last dot
// on. It is "" when that element has no dot, starts with its only dot
// (".glb") or is "..". filepath.Ext differs on both counts: it gives ".glb"
// an extension and stops at a trailing separator. Like win32, it sets aside
// a drive letter (C:) but reads no UNC volume, so //host/a.png ends in a.png
// where filepath.Base finds no element.
func Extname(path string) string {
	start := 0
	if os.PathSeparator == '\\' && len(path) >= 2 && path[1] == ':' {
		if c := path[0]; 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' {
			start = 2
		}
	}
	end := len(path)
	for end > start && os.IsPathSeparator(path[end-1]) {
		end--
	}
	name := path[start:end]
	for i := len(name) - 1; i >= 0; i-- {
		if os.IsPathSeparator(name[i]) {
			name = name[i+1:]
			break
		}
	}
	if name == ".." {
		return ""
	}
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		return name[dot:]
	}
	return ""
}

// IsSpace reports whether r is white space to JavaScript's
// String.prototype.trim and the \s of its regular expressions: the Unicode
// space separators, the line terminators, tab, vertical tab, form feed and
// the byte order mark. Unlike unicode.IsSpace it excludes U+0085 (next
// line) and includes U+FEFF.
func IsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// Trim is String.prototype.trim.
func Trim(s string) string { return strings.TrimFunc(s, IsSpace) }

// FormatNumber is String(n).
func FormatNumber(n float64) string {
	switch {
	case math.IsNaN(n):
		return "NaN"
	case math.IsInf(n, 1):
		return "Infinity"
	case math.IsInf(n, -1):
		return "-Infinity"
	case n == 0:
		return "0" // also -0
	}
	// encoding/json formats a float64 as ECMAScript's Number::toString.
	b, _ := json.Marshal(n)
	return string(b)
}

// separators are U+2028 and U+2029, which encoding/json escapes and
// JSON.stringify does not.
var separators = strings.NewReplacer(`\u2028`, string(rune(0x2028)), `\u2029`, string(rune(0x2029)))

// StringifyString is JSON.stringify of a string.
func StringifyString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return separators.Replace(strings.TrimSuffix(buf.String(), "\n"))
}
