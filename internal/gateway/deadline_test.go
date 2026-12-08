package gateway

import (
	"bufio"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/testutil"
)

// rawRequest sends a request's head (and some body) over a raw connection, then waits up to wait for the server to
// answer or close, returning how long that took.
func rawRequest(t *testing.T, h *harness, head, body string, wait time.Duration) time.Duration {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(h.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	if _, err := io.WriteString(conn, head+body); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	_, _ = io.ReadAll(conn)
	return time.Since(start)
}

func TestBodyThatNeverArrives(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{extra: "server: { request_body_timeout: 300ms }\n"}, map[string]*testutil.Fake{"alpha": fake})
	head := func(token string) string {
		return "POST /v1/chat/completions HTTP/1.1\r\nHost: aigw\r\nAuthorization: Bearer " + token +
			"\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n"
	}
	// Before authentication: a wrong token, and a body announced but never sent. The connection goes at the deadline
	// instead of being held for good.
	if took := rawRequest(t, h, head("wrong"), "", 5*time.Second); took > 2*time.Second {
		t.Errorf("held for %v before authentication", took)
	}
	// After authentication, a body that stalls partway is a failed read, answered or closed at the deadline.
	if took := rawRequest(t, h, head(tokenAgent), `{"model":`, 5*time.Second); took > 2*time.Second {
		t.Errorf("held for %v after authentication", took)
	}
}

func TestClientThatStopsReading(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	big := strings.Repeat("x", 64<<10)
	words := make([]string, 1000) // 64 MiB of stream, well past any socket buffer
	for i := range words {
		words[i] = big
	}
	fake.SetWords(words...)
	h := newHarness(t, harnessOptions{extra: "server: { write_timeout: 300ms }\n"}, map[string]*testutil.Fake{"alpha": fake})
	conn, err := net.Dial("tcp", strings.TrimPrefix(h.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	body := `{"model":"alpha/m1","stream":true,"messages":[]}`
	_, _ = io.WriteString(conn, "POST /v1/chat/completions HTTP/1.1\r\nHost: aigw\r\nAuthorization: Bearer "+tokenAgent+
		"\r\nContent-Type: application/json\r\nContent-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"+body)
	// Read the status line, then nothing more: aigw's writes back up, and the write deadline cuts the stream.
	if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || !strings.Contains(line, "200") {
		t.Fatalf("%q %v", line, err)
	}
	waitFor(t, "the stream cut as cancelled", outcome(h, "cancelled"))
	waitFor(t, "no stream active", func() bool { return h.metric("aigw_streams_active", nil) == 0 })
}
