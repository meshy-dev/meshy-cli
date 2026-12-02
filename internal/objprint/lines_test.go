package objprint

import (
	"bytes"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

func TestDecodeUTF8ReplacesMaximalSubparts(t *testing.T) {
	// What Node's Buffer.toString("utf8") gives for the same bytes.
	in := []byte{0xe2, 0x82, 0x41, 0xf0, 0x9f, 0x98, 0x41, 0xed, 0xa0, 0x80, 0xc0, 0x80, 0xff, 0xc3, 0xa9}
	want := "�A�A������é"
	if got := string(decodeUTF8(in)); got != want {
		t.Errorf("decodeUTF8 = %q, want %q", got, want)
	}
}

// Decoding in chunks gives the same text as decoding everything at once,
// wherever the chunks are cut.
func TestNodeDecoderChunksDecodeAsAWhole(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	pieces := [][]byte{
		[]byte("a"), []byte("é"), []byte("€"), []byte("😀"), {0xff}, {0x80}, {0xe2, 0x82}, {0xf0, 0x9f, 0x98},
		{0xed, 0xa0, 0x80}, {0xc0, 0x80}, {0xf4, 0x90, 0x80, 0x80}, {0xe0, 0x80}, []byte("\n"),
	}
	for range 5000 {
		var in []byte
		for range r.IntN(12) {
			in = append(in, pieces[r.IntN(len(pieces))]...)
		}
		var d nodeDecoder
		var got []byte
		for rest := in; len(rest) > 0; {
			n := 1 + r.IntN(len(rest))
			got = append(got, d.write(rest[:n])...)
			rest = rest[n:]
		}
		got = append(got, d.end()...)
		if want := decodeUTF8(in); !bytes.Equal(got, want) {
			t.Fatalf("% x: chunked %q, whole %q", in, got, want)
		}
	}
}

func TestUTF16Len(t *testing.T) {
	if got := utf16Len([]byte("aé€😀")); got != 5 {
		t.Errorf("utf16Len = %d, want 5", got)
	}
}

type line struct {
	text, eol string
	no        int
}

func readLines(t *testing.T, content string) ([]line, int, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "in.obj")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	var got []line
	n, err := forEachLine(p, func(text, eol string, no int) error {
		got = append(got, line{text, eol, no})
		return nil
	}, nil)
	return got, n, err
}

func TestForEachLineKeepsTerminators(t *testing.T) {
	setChunk(t, 3, maxLineUnits)
	got, n, err := readLines(t, "a\r\nbb\ncc\r\r\n\nlast\r")
	if err != nil {
		t.Fatal(err)
	}
	want := []line{{"a", "\r\n", 1}, {"bb", "\n", 2}, {"cc\r", "\r\n", 3}, {"", "\n", 4}, {"last\r", "", 5}}
	if n != 5 || len(got) != len(want) {
		t.Fatalf("got %d lines %v, want %v", n, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d = %+v, want %+v", i+1, got[i], want[i])
		}
	}
}

func TestForEachLineRefusesALongLine(t *testing.T) {
	// The check runs after each chunk, on the text of the unfinished line
	// in UTF-16 units: a 4-unit line passes whole, a line still unfinished
	// past 4 units after a chunk fails, numbered as the next line.
	setChunk(t, 4, 4)
	if _, _, err := readLines(t, "abcd\nxy\n"); err != nil {
		t.Fatalf("short lines: %v", err)
	}
	_, _, err := readLines(t, "ab\ncdefgh\n")
	e, ok := err.(*output.Error)
	if !ok || e.Code != output.CodeValidation || !strings.Contains(e.Message, "line 2 exceeds 4 characters") {
		t.Fatalf("err = %v", err)
	}
	// 😀 is one character but two UTF-16 units.
	if _, _, err := readLines(t, "😀😀😀\n"); err == nil {
		t.Fatal("three astral characters are six units")
	}
}

func setChunk(t *testing.T, chunk, max int) {
	t.Helper()
	oldChunk, oldMax := readChunk, maxLineUnits
	readChunk, maxLineUnits = chunk, max
	t.Cleanup(func() { readChunk, maxLineUnits = oldChunk, oldMax })
}
