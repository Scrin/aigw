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
}

// NewReader returns a reader of the events in r.
func NewReader(r io.Reader) *Reader { return &Reader{r: bufio.NewReaderSize(r, 64<<10)} }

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
		line, err := r.r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// A long line: gather it whole, within the bound.
			buf := append([]byte(nil), line...)
			for errors.Is(err, bufio.ErrBufferFull) {
				if len(buf) > MaxEventSize {
					r.err = ErrEventTooLarge
					return Event{}, r.err
				}
				line, err = r.r.ReadSlice('\n')
				buf = append(buf, line...)
			}
			line = buf
		}
		if err != nil && !errors.Is(err, io.EOF) {
			r.err = err
			return Event{}, err
		}
		eof := errors.Is(err, io.EOF)
		size += len(line)
		if size > MaxEventSize {
			r.err = ErrEventTooLarge
			return Event{}, r.err
		}
		text := strings.TrimRight(string(line), "\r\n")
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
		for line := range bytes.SplitSeq(ev.Data, []byte("\n")) {
			b.WriteString("data: ")
			b.Write(line)
			b.WriteByte('\n')
		}
	}
	b.WriteByte('\n')
	_, err := w.Write(b.Bytes())
	return err
}
