// Package sse reads and writes server-sent events: the framing every streaming API aigw speaks shares. An event is
// optional event:, id: and retry: fields and data: lines, ended by a blank line; comments (lines starting with ':')
// are kept as events of their own, so keep-alives can be relayed.
package sse

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxEventSize bounds one event, so a broken or hostile stream can't grow a buffer without limit. It's far above any
// chunk a model streams; responses with large inline data are better sent unstreamed.
const MaxEventSize = 64 << 20

// ErrEventTooLarge is returned for an event over MaxEventSize.
var ErrEventTooLarge = errors.New("an SSE event is larger than 64 MiB")

// Event is one server-sent event.
type Event struct {
	Name  string // the event: field, "" for the default "message"
	Data  []byte // the data: lines, joined with \n
	ID    string
	Retry string
	// Comment is set, alone, for a comment line.
	Comment string
	// HasData tells an event with an empty data: line from one without any.
	HasData bool
}

// IsComment reports whether the event is a comment.
func (e Event) IsComment() bool { return e.Comment != "" && !e.HasData && e.Name == "" }

// Reader reads events from a stream.
type Reader struct {
	r   *bufio.Reader
	err error
	// skipLF is set after a CR: an LF right behind it ends the same line.
	skipLF bool
}

// NewReader returns a reader of the events in r.
func NewReader(r io.Reader) *Reader { return &Reader{r: bufio.NewReaderSize(r, 64<<10)} }

// readLine reads one line without its end, which is CR, LF or CRLF, as the spec says: a reader that split on LF alone
// would see one event where a client sees two. It reports whether the stream ended with the line, and fails a line
// longer than budget.
func (r *Reader) readLine(budget int) (string, bool, error) {
	var b []byte
	for {
		c, err := r.r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return string(b), true, nil
			}
			return "", false, err
		}
		if r.skipLF {
			r.skipLF = false
			if c == '\n' {
				continue
			}
		}
		switch c {
		case '\n':
			return string(b), false, nil
		case '\r':
			r.skipLF = true
			return string(b), false, nil
		}
		if len(b) >= budget {
			return "", false, ErrEventTooLarge
		}
		b = append(b, c)
	}
}

// Next returns the next event, or io.EOF at the end of the stream. A stream that ends in the middle of an event
// returns that event first.
func (r *Reader) Next() (Event, error) {
	if r.err != nil {
		return Event{}, r.err
	}
	var ev Event
	var data bytes.Buffer
	started := false
	size := 0
	for {
		text, eof, err := r.readLine(MaxEventSize - size)
		if err != nil {
			r.err = err
			return Event{}, err
		}
		size += len(text) + 1
		switch {
		case text == "" && !eof:
			if started {
				ev.Data = data.Bytes()
				return ev, nil
			}
			continue // blank lines between events
		case text == "" && eof:
			r.err = io.EOF
			if started {
				ev.Data = data.Bytes()
				return ev, nil
			}
			return Event{}, io.EOF
		case strings.HasPrefix(text, ":"):
			if !started {
				c := strings.TrimPrefix(text, ":")
				if c == "" {
					c = " "
				}
				if eof {
					r.err = io.EOF
				}
				return Event{Comment: c}, nil
			}
			// A comment inside an event is ignored, as the spec says.
		default:
			started = true
			field, value, found := strings.Cut(text, ":")
			if found {
				value = strings.TrimPrefix(value, " ")
			}
			switch field {
			case "event":
				ev.Name = value
			case "data":
				if ev.HasData {
					data.WriteByte('\n')
				}
				data.WriteString(value)
				ev.HasData = true
			case "id":
				ev.ID = value
			case "retry":
				ev.Retry = value
			}
		}
		if size > MaxEventSize {
			r.err = ErrEventTooLarge
			return Event{}, r.err
		}
		if eof {
			r.err = io.EOF
			if started {
				ev.Data = data.Bytes()
				return ev, nil
			}
			return Event{}, io.EOF
		}
	}
}

// Write writes an event in the SSE framing.
func Write(w io.Writer, ev Event) error {
	var b bytes.Buffer
	if ev.IsComment() {
		fmt.Fprintf(&b, ":%s\n\n", strings.TrimPrefix(ev.Comment, " "))
		_, err := w.Write(b.Bytes())
		return err
	}
	if ev.Name != "" {
		fmt.Fprintf(&b, "event: %s\n", ev.Name)
	}
	if ev.ID != "" {
		fmt.Fprintf(&b, "id: %s\n", ev.ID)
	}
	if ev.Retry != "" {
		fmt.Fprintf(&b, "retry: %s\n", ev.Retry)
	}
	if ev.HasData || len(ev.Data) > 0 {
		// A CR in the data would end a line for the client: write it as the line break it is.
		data := bytes.ReplaceAll(bytes.ReplaceAll(ev.Data, []byte("\r\n"), []byte("\n")), []byte("\r"), []byte("\n"))
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			b.WriteString("data: ")
			b.Write(line)
			b.WriteByte('\n')
		}
	}
	b.WriteByte('\n')
	_, err := w.Write(b.Bytes())
	return err
}
