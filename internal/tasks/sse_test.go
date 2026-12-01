package tasks

import (
	"reflect"
	"strings"
	"testing"
)

// parseAll feeds input to a new parser in pieces of size n (all at once when n
// is 0) and returns every event, ending the stream.
func parseAll(t *testing.T, input string, n int) []Event {
	t.Helper()
	p := newSSEParser(DefaultMaxEventBytes)
	var got []Event
	b := []byte(input)
	if n == 0 {
		n = len(b) + 1
	}
	for len(b) > 0 {
		k := min(n, len(b))
		ev, err := p.feed(b[:k])
		if err != nil {
			t.Fatalf("feed: %v", err)
		}
		got = append(got, ev...)
		b = b[k:]
	}
	ev, err := p.end()
	if err != nil {
		t.Fatalf("end: %v", err)
	}
	return append(got, ev...)
}

func TestSSEParser(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  []Event
	}{
		{"named event", "event:error\ndata:{\"a\":1}\n\n", []Event{{"error", `{"a":1}`}}},
		{"default name", "data: x\n\n", []Event{{"message", "x"}}},
		{"one space dropped", "data:  x\n\n", []Event{{"message", " x"}}},
		{"data lines joined", "data:a\ndata:b\n\n", []Event{{"message", "a\nb"}}},
		{"CRLF", "data:a\r\n\r\ndata:b\r\n\r\n", []Event{{"message", "a"}, {"message", "b"}}},
		{"CR", "data:a\r\rdata:b\r\r", []Event{{"message", "a"}, {"message", "b"}}},
		{"comments", ": keep-alive\n\n:x\ndata:a\n\n", []Event{{"message", "a"}}},
		{"no data no event", "event:message\n\n", nil},
		{"field without colon", "data\n\n", []Event{{"message", ""}}},
		{"unknown, id and retry fields", "id:7\nretry:10\nfoo:bar\ndata:a\n\n", []Event{{"message", "a"}}},
		{"byte order mark", "\xef\xbb\xbfdata:a\n\n", []Event{{"message", "a"}}},
		{"last event without a blank line", "data:a\n\ndata:b", []Event{{"message", "a"}, {"message", "b"}}},
		{"multi-byte text", "data:é中\n\n", []Event{{"message", "é中"}}},
		{"name resets per event", "event:x\ndata:1\n\ndata:2\n\n", []Event{{"x", "1"}, {"message", "2"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The same events whatever the chunk boundaries: whole, one byte
			// at a time, and in twos (a CRLF or a multi-byte rune split).
			for _, n := range []int{0, 1, 2, 3} {
				got := parseAll(t, c.input, n)
				if !reflect.DeepEqual(got, c.want) {
					t.Errorf("chunk size %d: got %q, want %q", n, got, c.want)
				}
			}
		})
	}
}

func TestSSEParserCRAtChunkEnd(t *testing.T) {
	p := newSSEParser(DefaultMaxEventBytes)
	ev, _ := p.feed([]byte("data:a\r"))
	if len(ev) != 0 {
		t.Fatalf("dispatched before the line ended: %q", ev)
	}
	// The LF completes the CRLF; it is not a second, empty line.
	ev, _ = p.feed([]byte("\n"))
	if len(ev) != 0 {
		t.Fatalf("CRLF split across chunks read as two line endings: %q", ev)
	}
	ev, _ = p.feed([]byte("\r\n"))
	if want := []Event{{"message", "a"}}; !reflect.DeepEqual(ev, want) {
		t.Fatalf("got %q, want %q", ev, want)
	}
}

func TestSSEParserLimits(t *testing.T) {
	p := newSSEParser(16)
	if _, err := p.feed([]byte("data:" + strings.Repeat("x", 8) + "\ndata:" + strings.Repeat("y", 8) + "\n")); err == nil {
		t.Error("an event over the limit was accepted")
	}
	p = newSSEParser(16)
	if _, err := p.feed([]byte("data:" + strings.Repeat("x", 20))); err == nil {
		t.Error("a line over the limit without an ending was accepted")
	}
	p = newSSEParser(16)
	if _, err := p.feed([]byte("data:" + strings.Repeat("x", 9) + "\n\n" + "data:" + strings.Repeat("y", 9) + "\n\n")); err != nil {
		t.Errorf("two events each under the limit were refused: %v", err)
	}
}
