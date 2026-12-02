package objprint

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf8"

	"github.com/meshy-dev/meshy-cli/internal/output"
)

// readChunk is how many bytes are read at a time, and maxLineUnits the
// longest line accepted, in UTF-16 code units (JavaScript string length):
// a longer "line" is not a text OBJ, and refusing it keeps the buffer
// bounded. The line check runs after each chunk, as 0.8.8's did, so where it
// trips depends on both. Tests make them small.
var (
	readChunk    = 256 * 1024
	maxLineUnits = 16 * 1024 * 1024
)

// lineFunc receives one line without its terminator, the terminator ("\n",
// "\r\n", or "" for a final unterminated line) and its 1-based number.
type lineFunc func(text, eol string, lineNo int) error

// forEachLine reads path line by line and returns how many lines it has.
// The bytes are decoded as UTF-8 the way Node's StringDecoder does, so an
// invalid sequence becomes U+FFFD in the text exactly where 0.8.8 put one.
// afterChunk, when set, runs after every chunk (a writer flushes there).
func forEachLine(path string, onLine lineFunc, afterChunk func() error) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, readError(path, err)
	}
	defer f.Close()
	buf := make([]byte, readChunk)
	var (
		dec    nodeDecoder
		carry  []byte // decoded text of the line not yet terminated
		units  int    // len(carry) in UTF-16 code units
		lineNo int
	)
	for {
		n, rerr := io.ReadFull(f, buf)
		if n > 0 {
			text := dec.write(buf[:n])
			start := 0
			for {
				i := bytes.IndexByte(text[start:], '\n')
				if i < 0 {
					break
				}
				end := start + i
				line := text[start:end]
				if start == 0 && len(carry) > 0 {
					line = append(carry, line...)
				}
				eol := "\n"
				if len(line) > 0 && line[len(line)-1] == '\r' {
					line, eol = line[:len(line)-1], "\r\n"
				}
				lineNo++
				if err := onLine(string(line), eol, lineNo); err != nil {
					return lineNo, err
				}
				start = end + 1
			}
			if start > 0 {
				carry = append(carry[:0], text[start:]...)
				units = utf16Len(carry)
			} else {
				carry = append(carry, text...)
				units += utf16Len(text)
			}
			if units > maxLineUnits {
				return lineNo, output.Errorf(output.CodeValidation, "line %d exceeds %d characters; not a text OBJ file", lineNo+1, maxLineUnits)
			}
			if afterChunk != nil {
				if err := afterChunk(); err != nil {
					return lineNo, err
				}
			}
		}
		if rerr == io.EOF || errors.Is(rerr, io.ErrUnexpectedEOF) {
			break
		}
		if rerr != nil {
			return lineNo, readError(path, rerr)
		}
	}
	carry = append(carry, dec.end()...)
	if len(carry) > 0 {
		lineNo++
		if err := onLine(string(carry), "", lineNo); err != nil {
			return lineNo, err
		}
		if afterChunk != nil {
			if err := afterChunk(); err != nil {
				return lineNo, err
			}
		}
	}
	return lineNo, nil
}

func readError(path string, err error) error {
	return &output.Error{Code: output.CodeLocalIO, Message: fmt.Sprintf("failed to read %s: %v", path, err), Err: err}
}

// utf16Len is the length of valid UTF-8 text in UTF-16 code units: one per
// character, two for one outside the Basic Multilingual Plane.
func utf16Len(b []byte) int {
	n := 0
	for _, c := range b {
		if c&0xC0 != 0x80 {
			n++
		}
		if c >= 0xF0 {
			n++
		}
	}
	return n
}

// nodeDecoder decodes a byte stream in chunks as Node's StringDecoder does
// for UTF-8: the bytes of a character cut off at the end of a chunk are held
// back and finished with the next one, by the same rule, so the text
// available after each chunk (and with it the line-length check) matches.
type nodeDecoder struct {
	held     [4]byte
	buffered int
	missing  int
}

func (d *nodeDecoder) write(data []byte) []byte {
	var prepend []byte
	if d.missing > 0 {
		// A byte that is not a continuation byte ends the held character
		// early and starts a new one.
		for i := 0; i < len(data) && i < d.missing; i++ {
			if data[i]&0xC0 != 0x80 {
				d.missing = 0
				copy(d.held[d.buffered:], data[:i])
				d.buffered += i
				data = data[i:]
				break
			}
		}
		found := min(len(data), d.missing)
		copy(d.held[d.buffered:], data[:found])
		data = data[found:]
		d.missing -= found
		d.buffered += found
		if d.missing == 0 {
			prepend = append([]byte(nil), decodeUTF8(d.held[:d.buffered])...)
			d.buffered = 0
		}
	}
	if len(data) == 0 {
		return prepend
	}
	if data[len(data)-1]&0x80 != 0 {
		// Find where the last character starts and whether it is complete.
	lookback:
		for i := len(data) - 1; ; i-- {
			d.buffered++
			if data[i]&0xC0 == 0x80 {
				if d.buffered >= 4 || i == 0 {
					d.buffered = 0
					break
				}
				continue
			}
			switch {
			case data[i]&0xE0 == 0xC0:
				d.missing = 2
			case data[i]&0xF0 == 0xE0:
				d.missing = 3
			case data[i]&0xF8 == 0xF0:
				d.missing = 4
			default:
				d.buffered = 0
				break lookback
			}
			if d.buffered >= d.missing {
				d.missing, d.buffered = 0, 0
			}
			d.missing -= d.buffered
			break
		}
	}
	if d.buffered > 0 {
		n := len(data) - d.buffered
		copy(d.held[:], data[n:])
		data = data[:n]
	}
	body := decodeUTF8(data)
	if prepend == nil {
		return body
	}
	return append(prepend, body...)
}

// end returns the text of a character still held at the end of the stream.
func (d *nodeDecoder) end() []byte {
	if d.buffered == 0 {
		return nil
	}
	b := decodeUTF8(d.held[:d.buffered])
	d.buffered, d.missing = 0, 0
	return b
}

// decodeUTF8 decodes b as the WHATWG UTF-8 decoder (and so V8) does: each
// maximal ill-formed subsequence becomes one U+FFFD. Go's own decoding
// replaces every invalid byte instead, so a truncated three-byte character
// would give two replacement characters where Node gives one. Valid input
// is returned as is.
func decodeUTF8(b []byte) []byte {
	if utf8.Valid(b) {
		return b
	}
	const replacement = "�"
	out := make([]byte, 0, len(b)+16)
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			out = append(out, c)
			i++
			continue
		}
		need, lower, upper := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 1
		case c >= 0xE0 && c <= 0xEF:
			need = 2
			if c == 0xE0 {
				lower = 0xA0
			} else if c == 0xED {
				upper = 0x9F
			}
		case c >= 0xF0 && c <= 0xF4:
			need = 3
			if c == 0xF0 {
				lower = 0x90
			} else if c == 0xF4 {
				upper = 0x8F
			}
		default:
			out = append(out, replacement...)
			i++
			continue
		}
		j := i + 1
		ok := true
		for k := 0; k < need; k++ {
			if j >= len(b) || b[j] < lower || b[j] > upper {
				ok = false
				break
			}
			lower, upper = 0x80, 0xBF
			j++
		}
		if ok {
			out = append(out, b[i:j]...)
		} else {
			// The byte that broke the sequence is not consumed: it starts
			// the next one.
			out = append(out, replacement...)
		}
		i = j
	}
	return out
}
