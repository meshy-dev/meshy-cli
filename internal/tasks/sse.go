package tasks

import (
	"bytes"
	"fmt"
	"strings"
)

// DefaultMaxEventBytes bounds one Server-Sent Event (its data lines, or one
// line without an ending), so a broken stream cannot grow memory without end.
// Each event is the whole task, and its input echoes the create request: a
// model-edit selection of 500,000 face indices, each below 4,000,000, is up to
// 4,000,000 bytes on its own. The bound is the one a JSON response gets, so
// the stream reads any task that tasks get reads.
const DefaultMaxEventBytes = 16 << 20

// Event is one dispatched Server-Sent Event.
type Event struct {
	// Name is the event type; "message" when the event named none.
	Name string
	// Data is the event's data lines joined with "\n".
	Data string
}

// sseParser follows the WHATWG EventSource parsing rules: lines end at CR, LF
// or CRLF (a CR at the end of a chunk waits for the next one, in case an LF
// follows), an empty line dispatches the event, data lines are joined with
// "\n", lines starting with ':' are comments and a leading byte order mark is
// dropped. Only the event and data fields are read: this client does not
// reconnect, so id and retry, like unknown fields, are ignored. CR and LF
// never occur inside a UTF-8 multi-byte sequence, so splitting bytes is
// splitting text.
type sseParser struct {
	max int
	buf []byte
	// scanned is how much of buf holds no line ending, so the search for
	// the next one resumes there instead of rereading a long line.
	scanned   int
	started   bool
	event     string
	data      []string
	dataBytes int
}

func newSSEParser(maxEventBytes int) *sseParser {
	return &sseParser{max: maxEventBytes}
}

// feed takes the next bytes of the stream and returns the events they
// complete.
func (p *sseParser) feed(chunk []byte) ([]Event, error) {
	p.buf = append(p.buf, chunk...)
	return p.consume(false)
}

// end flushes the stream: a last line without an ending is processed, and a
// pending event is dispatched as if a blank line followed.
func (p *sseParser) end() ([]Event, error) {
	out, err := p.consume(true)
	if err != nil {
		return out, err
	}
	if len(p.buf) > 0 {
		line := string(p.buf)
		p.buf, p.scanned = nil, 0
		if err := p.line(line, &out); err != nil {
			return out, err
		}
	}
	p.dispatch(&out)
	return out, nil
}

func (p *sseParser) consume(final bool) ([]Event, error) {
	var out []Event
	if !p.started {
		if len(p.buf) < 3 && bytes.HasPrefix([]byte("\xef\xbb\xbf"), p.buf) && !final {
			return nil, nil // maybe the start of a byte order mark
		}
		p.buf = bytes.TrimPrefix(p.buf, []byte("\xef\xbb\xbf"))
		p.started = true
	}
	start := 0
	for {
		i := bytes.IndexAny(p.buf[p.scanned:], "\r\n")
		if i < 0 {
			p.scanned = len(p.buf)
			break
		}
		end := p.scanned + i
		next := end + 1
		if p.buf[end] == '\r' {
			if end == len(p.buf)-1 && !final {
				p.scanned = end
				break // half of a CRLF, maybe
			}
			if end+1 < len(p.buf) && p.buf[end+1] == '\n' {
				next = end + 2
			}
		}
		if err := p.line(string(p.buf[start:end]), &out); err != nil {
			return out, err
		}
		start, p.scanned = next, next
	}
	if start > 0 {
		p.buf = append(p.buf[:0], p.buf[start:]...)
		p.scanned -= start
	}
	if len(p.buf) > p.max {
		return out, fmt.Errorf("an SSE line exceeds %d bytes without a line ending", p.max)
	}
	return out, nil
}

func (p *sseParser) line(line string, out *[]Event) error {
	if line == "" {
		p.dispatch(out)
		return nil
	}
	if strings.HasPrefix(line, ":") {
		return nil
	}
	field, value, found := strings.Cut(line, ":")
	if found {
		value = strings.TrimPrefix(value, " ")
	}
	switch field {
	case "event":
		p.event = value
	case "data":
		p.dataBytes += len(value) + 1
		if p.dataBytes > p.max {
			return fmt.Errorf("an SSE event exceeds %d bytes", p.max)
		}
		p.data = append(p.data, value)
	}
	return nil
}

func (p *sseParser) dispatch(out *[]Event) {
	if len(p.data) > 0 {
		name := p.event
		if name == "" {
			name = "message"
		}
		*out = append(*out, Event{Name: name, Data: strings.Join(p.data, "\n")})
	}
	p.event = ""
	p.data = nil
	p.dataBytes = 0
}
