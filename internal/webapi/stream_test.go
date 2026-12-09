package webapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/sse"
)

// streamClient reads a stream's events as they come.
type streamClient struct {
	t      *testing.T
	resp   *http.Response
	events chan sse.Event
	cancel context.CancelFunc
}

func (f *fixture) openStream(c *http.Cookie) *streamClient {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", f.srv.URL+"/ui/api/stream", nil)
	if c != nil {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		f.t.Fatal(err)
	}
	s := &streamClient{t: f.t, resp: resp, events: make(chan sse.Event, 64), cancel: cancel}
	if resp.StatusCode != 200 {
		return s
	}
	go func() {
		defer close(s.events)
		r := sse.NewReader(resp.Body)
		for {
			ev, err := r.Next()
			if err != nil {
				return
			}
			s.events <- ev
		}
	}()
	f.t.Cleanup(func() { cancel(); resp.Body.Close() })
	return s
}

// next is the next event, or fails after a while.
func (s *streamClient) next() sse.Event {
	s.t.Helper()
	select {
	case ev, ok := <-s.events:
		if !ok {
			s.t.Fatal("the stream ended")
		}
		return ev
	case <-time.After(5 * time.Second):
		s.t.Fatal("no event")
		return sse.Event{}
	}
}

// nextOf is the next event that isn't a ping: under load, a short ping can come before a frame.
func (s *streamClient) nextOf() sse.Event {
	s.t.Helper()
	for {
		if ev := s.next(); ev.Name != "ping" {
			return ev
		}
	}
}

// ends waits for the stream to end.
func (s *streamClient) ends() {
	s.t.Helper()
	for {
		select {
		case _, ok := <-s.events:
			if !ok {
				return
			}
		case <-time.After(5 * time.Second):
			s.t.Fatal("the stream didn't end")
		}
	}
}

func (r *recorder) ends() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.streamEnds)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStreamSnapshotFramesAndPings(t *testing.T) {
	f := newFixture(t, aliceWith("stream: { ping: 50ms },"))
	_, c := f.login()
	s := f.openStream(c)
	if s.resp.StatusCode != 200 || s.resp.Header.Get("Content-Type") != "text/event-stream" || s.resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("stream: %d %v", s.resp.StatusCode, s.resp.Header)
	}
	if ev := s.next(); ev.Name != "snapshot" || !bytes.Contains(ev.Data, []byte(`"epoch":`)) {
		t.Fatalf("first event: %s %s", ev.Name, ev.Data)
	}
	call := f.hub.CallStarted(observe.CallStart{Arrived: f.clk.Now(), API: "openai_chat_completions", Client: "c"})
	f.hub.Frame(false)
	if ev := s.nextOf(); ev.Name != "requests" || !bytes.Contains(ev.Data, []byte(`"phase":"routing"`)) {
		t.Errorf("after a call started: %s %s", ev.Name, ev.Data)
	}
	call.Rejected("bad_model", 400)
	if ev := s.next(); ev.Name != "ping" || !bytes.Contains(ev.Data, []byte(`"now"`)) {
		t.Errorf("with nothing sent for ui.stream.ping: %s %s", ev.Name, ev.Data)
	}
	if code, _, _ := f.do("GET", "/ui/api/stream", "", nil); code != 401 {
		t.Errorf("a stream without a session: %d", code)
	}
	s.cancel()
	waitFor(t, "the stream to end", func() bool { return slices.Equal(f.obs.ends(), []string{"client_gone"}) })
	f.obs.mu.Lock()
	defer f.obs.mu.Unlock()
	if f.obs.streams != 0 || f.obs.events["snapshot"] != 1 || f.obs.events["requests"] != 1 || f.obs.events["ping"] < 1 {
		t.Errorf("streams %d, events %v", f.obs.streams, f.obs.events)
	}
}

func TestStreamLimit(t *testing.T) {
	f := newFixture(t, aliceWith("stream: { max_streams: 1 },"))
	_, c := f.login()
	s := f.openStream(c)
	s.next()
	second := f.openStream(c)
	if second.resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a stream past ui.stream.max_streams: %d", second.resp.StatusCode)
	}
	f.obs.mu.Lock()
	defer f.obs.mu.Unlock()
	if !slices.Equal(f.obs.streamRefused, []string{"limit"}) {
		t.Errorf("refusals %v", f.obs.streamRefused)
	}
}

func TestStreamEndsWithItsSession(t *testing.T) {
	f := newFixture(t, aliceConfig())
	_, c := f.login()
	s := f.openStream(c)
	s.next()
	f.do("POST", "/ui/api/logout", "{}", jsonHeaders, c)
	if ev := s.next(); ev.Name != "bye" || !bytes.Contains(ev.Data, []byte("session_ended")) {
		t.Errorf("after logout: %s %s", ev.Name, ev.Data)
	}
	s.ends()
	waitFor(t, "the end to be counted", func() bool { return slices.Equal(f.obs.ends(), []string{"session_ended"}) })
}

func TestStreamEndsAtShutdown(t *testing.T) {
	f := newFixture(t, aliceConfig())
	_, c := f.login()
	s := f.openStream(c)
	s.next()
	f.hub.ShuttingDown(true)
	f.api.Shutdown()
	if ev := s.next(); ev.Name != "server" || !bytes.Contains(ev.Data, []byte(`"shutting_down":true`)) {
		t.Errorf("first, that aigw is shutting down: %s %s", ev.Name, ev.Data)
	}
	if ev := s.next(); ev.Name != "bye" || !bytes.Contains(ev.Data, []byte("shutdown")) {
		t.Errorf("then goodbye: %s %s", ev.Name, ev.Data)
	}
	s.ends()
	f.api.Shutdown() // twice is fine
}

// blockingWriter is a stream's writer that blocks every write until released, as a page that stopped reading does.
type blockingWriter struct {
	httptest.ResponseRecorder
	mu      sync.Mutex
	release chan struct{}
	writes  int
}

func (w *blockingWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	n := w.writes
	w.mu.Unlock()
	if n > 1 { // the snapshot goes through
		<-w.release
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ResponseRecorder.Write(b)
}

func (w *blockingWriter) written() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Body.String()
}

func TestASlowStreamIsEnded(t *testing.T) {
	f := newFixture(t, aliceWith("stream: { buffer: 1 },"))
	w := &blockingWriter{ResponseRecorder: *httptest.NewRecorder(), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		f.api.stream(w, httptest.NewRequest("GET", "/ui/api/stream", nil), Viewer{User: "alice", Role: "viewer", Via: "header"})
		close(done)
	}()
	waitFor(t, "the snapshot", func() bool { return strings.Contains(w.written(), "event: snapshot") })
	// One frame blocks in the write, one waits in the buffer, the third finds the buffer full.
	for range 3 {
		f.hub.CallStarted(observe.CallStart{Arrived: f.clk.Now(), Client: "c"})
		f.hub.Frame(false)
	}
	close(w.release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the slow stream didn't end")
	}
	if !strings.Contains(w.written(), "event: bye\ndata: {\"reason\":\"slow\"}") {
		t.Errorf("no goodbye: %s", w.written())
	}
	if got := f.obs.ends(); !slices.Equal(got, []string{"slow"}) {
		t.Errorf("ends %v", got)
	}
}

func TestStreamEndReasons(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{os.ErrDeadlineExceeded, "write_timeout"},
		{errors.New("broken pipe"), "client_gone"},
	} {
		if got := endReason(tc.err); got != tc.want {
			t.Errorf("%v: %s, want %s", tc.err, got, tc.want)
		}
	}
}
