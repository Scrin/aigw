package sse

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func readAll(t *testing.T, s string) []Event {
	t.Helper()
	r := NewReader(strings.NewReader(s))
	var out []Event
	for {
		ev, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
}

func TestRead(t *testing.T) {
	evs := readAll(t, "data: {\"a\":1}\n\nevent: response.created\ndata: x\ndata: y\nid: 7\n\n: keep-alive\n\ndata: [DONE]\n\n")
	if len(evs) != 4 {
		t.Fatalf("%d events: %+v", len(evs), evs)
	}
	if string(evs[0].Data) != `{"a":1}` || evs[0].Name != "" {
		t.Errorf("0: %+v", evs[0])
	}
	if evs[1].Name != "response.created" || string(evs[1].Data) != "x\ny" || evs[1].ID != "7" {
		t.Errorf("1: %+v", evs[1])
	}
	if !evs[2].IsComment() || evs[2].Comment != " keep-alive" {
		t.Errorf("2: %+v", evs[2])
	}
	if string(evs[3].Data) != "[DONE]" {
		t.Errorf("3: %+v", evs[3])
	}
}

func TestReadCRLFAndUnterminated(t *testing.T) {
	evs := readAll(t, "data: a\r\n\r\ndata: b")
	if len(evs) != 2 || string(evs[0].Data) != "a" || string(evs[1].Data) != "b" {
		t.Errorf("%+v", evs)
	}
}

func TestLongLine(t *testing.T) {
	long := strings.Repeat("x", 200<<10)
	evs := readAll(t, "data: "+long+"\n\n")
	if len(evs) != 1 || len(evs[0].Data) != len(long) {
		t.Errorf("got %d events", len(evs))
	}
}

func TestRoundTrip(t *testing.T) {
	in := []Event{
		{Data: []byte(`{"x":1}`), HasData: true},
		{Name: "response.output_text.delta", Data: []byte("line1\nline2"), HasData: true, ID: "3"},
		{Comment: " ping"},
		{Data: []byte(""), HasData: true},
	}
	var buf bytes.Buffer
	for _, e := range in {
		if err := Write(&buf, e); err != nil {
			t.Fatal(err)
		}
	}
	out := readAll(t, buf.String())
	if len(out) != len(in) {
		t.Fatalf("%d events back: %q", len(out), buf.String())
	}
	for i := range in {
		if out[i].Name != in[i].Name || string(out[i].Data) != string(in[i].Data) || out[i].ID != in[i].ID || out[i].IsComment() != in[i].IsComment() {
			t.Errorf("%d: %+v, want %+v", i, out[i], in[i])
		}
	}
}

func FuzzReader(f *testing.F) {
	f.Add("data: a\n\nevent: e\ndata: b\n\n: c\n\n")
	f.Add("data:\n\n\n\nid: 1\r\nretry: 3\r\n\r\n")
	f.Fuzz(func(t *testing.T, s string) {
		r := NewReader(strings.NewReader(s))
		for range 10000 {
			ev, err := r.Next()
			if err != nil {
				return
			}
			var buf bytes.Buffer
			if err := Write(&buf, ev); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestLineEndsAsTheSpecSays(t *testing.T) {
	// A lone CR ends a line, as it does for EventSource and the SDKs: one event per blank line, whatever the ends.
	r := NewReader(strings.NewReader("data: A\r\rdata: B\r\n\r\ndata: C\n\ndata: D\r"))
	var got []string
	for {
		ev, err := r.Next()
		if err != nil {
			break
		}
		got = append(got, string(ev.Data))
	}
	if strings.Join(got, "|") != "A|B|C|D" {
		t.Errorf("events %q", got)
	}
	// A CR in data is written as a line break, so the client splits it where aigw does.
	var b strings.Builder
	_ = Write(&b, Event{Data: []byte("x\ry\r\nz"), HasData: true})
	if b.String() != "data: x\ndata: y\ndata: z\n\n" {
		t.Errorf("written %q", b.String())
	}
}
