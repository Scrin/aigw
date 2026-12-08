// Package testutil has the fakes aigw's tests run against: an OpenAI-compatible backend whose behaviour each test
// scripts, so tests need no network.
package testutil

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"
)

// Received is one request the fake got.
type Received struct {
	Method, Path string
	Header       http.Header
	Body         map[string]any
	Raw          []byte
}

// Step scripts how the fake answers one inference request. The zero Step answers successfully.
type Step struct {
	// Status answers with this error status and Body (or an OpenAI-style error).
	Status     int
	RetryAfter string
	Body       string
	// Drop closes the connection without answering.
	Drop bool
	// CutBody answers 200 with the headers and part of the body, then closes the connection: a response cut short.
	CutBody bool
	// Switch answers 101 Switching Protocols and then holds the connection, silent, until the other side closes it.
	Switch bool
	// Stream answers a chat completion with a stream, whether the request asked for one or not.
	Stream bool
	// Stall waits before answering.
	Stall time.Duration
	// StallAfter, for a stream, waits StallFor after this many chunks.
	StallAfter int
	StallFor   time.Duration
	// BreakAfter, for a stream, drops the connection after this many chunks.
	BreakAfter int
	// NoUsage ignores stream_options.include_usage, as some backends do.
	NoUsage bool
	// Usage, when set, is the usage object to report instead of the fake's own, as raw JSON: a backend that reports
	// its own cost, as OpenRouter does, or token counts that don't add up.
	Usage string
}

// usage is the usage object to report: the step's, when it scripts one, else the fake's own.
func (s Step) usage(own map[string]any) any {
	if s.Usage == "" {
		return own
	}
	return json.RawMessage(s.Usage)
}

// Fake is a fake OpenAI-compatible backend under /v1.
type Fake struct {
	*httptest.Server
	mu           sync.Mutex
	models       []string
	modelsStatus int
	modelsBody   string
	modelsStall  time.Duration
	script       []Step
	received     []Received
	// Words are the content a successful completion streams, one chunk each.
	Words []string
	// modelFields are extra fields for every entry of the model list (SetModelFields).
	modelFields string
	// modelsSwitch answers the model list with 101 Switching Protocols (SwitchModels).
	modelsSwitch bool
}

// SetWords sets the content a successful completion streams, one chunk each, while the fake is serving.
func (f *Fake) SetWords(words ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Words = words
}

// SwitchModels makes the model list answer 101 Switching Protocols and hold the connection.
func (f *Fake) SwitchModels(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modelsSwitch = on
}

// SetModelFields adds fields to every entry of the model list, as raw JSON members, e.g. a pricing object.
func (f *Fake) SetModelFields(members string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modelFields = members
}

// NewFake starts a fake serving the given models.
func NewFake(models ...string) *Fake {
	f := &Fake{models: models, Words: []string{"Hel", "lo", "!"}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// BaseURL is the fake's OpenAI base URL.
func (f *Fake) BaseURL() string { return f.URL + "/v1" }

// SetModels changes the models the fake lists.
func (f *Fake) SetModels(models ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.models = models
}

// FailModels makes the model list answer with status (0 to answer again).
func (f *Fake) FailModels(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modelsStatus = status
}

// BreakModels makes the model list answer with a body that isn't a model list ("" to answer again).
func (f *Fake) BreakModels(body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modelsBody = body
}

// StallModels makes the model list wait before answering (0 to answer at once).
func (f *Fake) StallModels(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modelsStall = d
}

// Script queues how the next inference requests are answered, one step each.
func (f *Fake) Script(steps ...Step) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script = append(f.script, steps...)
}

// Received returns the inference requests the fake got.
func (f *Fake) Received() []Received {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Received(nil), f.received...)
}

// Last returns the last inference request the fake got.
func (f *Fake) Last() Received {
	r := f.Received()
	if len(r) == 0 {
		return Received{}
	}
	return r[len(r)-1]
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
		f.serveModels(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.received = append(f.received, Received{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body, Raw: raw})
	var step Step
	if len(f.script) > 0 {
		step, f.script = f.script[0], f.script[1:]
	}
	words := f.Words
	f.mu.Unlock()

	if step.Stall > 0 {
		select {
		case <-time.After(step.Stall):
		case <-r.Context().Done():
			return
		}
	}
	if step.Drop {
		drop(w)
		return
	}
	if step.Switch {
		switchProtocols(w)
		return
	}
	if step.CutBody {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"chatcmpl-1","object":`)
		drop(w)
		return
	}
	if step.Status != 0 {
		if step.RetryAfter != "" {
			w.Header().Set("Retry-After", step.RetryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(step.Status)
		b := step.Body
		if b == "" {
			b = fmt.Sprintf(`{"error":{"message":"fake error %d","type":"server_error"}}`, step.Status)
		}
		_, _ = io.WriteString(w, b)
		return
	}
	model, _ := body["model"].(string)
	switch r.URL.Path {
	case "/v1/chat/completions":
		if stream, _ := body["stream"].(bool); stream || step.Stream {
			f.streamChat(w, r, model, body, step, words)
			return
		}
		writeJSON(w, map[string]any{
			"id": "chatcmpl-1", "object": "chat.completion", "created": 1, "model": model,
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": strings.Join(words, "")},
			}},
			"usage": step.usage(map[string]any{
				"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15,
				"prompt_tokens_details": map[string]any{"cached_tokens": 4},
			}),
		})
	case "/v1/embeddings":
		writeJSON(w, map[string]any{
			"object": "list", "model": model,
			"data":  []any{map[string]any{"object": "embedding", "index": 0, "embedding": []float64{0.1, 0.2}}},
			"usage": step.usage(map[string]any{"prompt_tokens": 3, "total_tokens": 3}),
		})
	case "/v1/responses":
		f.serveResponses(w, r, model, body, step, words)
	default:
		http.NotFound(w, r)
	}
}

func (f *Fake) serveModels(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	models, status, body, stall, extra := f.models, f.modelsStatus, f.modelsBody, f.modelsStall, f.modelFields
	switching := f.modelsSwitch
	f.mu.Unlock()
	if switching {
		switchProtocols(w)
		return
	}
	if stall > 0 {
		select {
		case <-time.After(stall):
		case <-r.Context().Done():
			return
		}
	}
	if body != "" {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	data := make([]any, 0, len(models))
	for _, m := range models {
		entry := map[string]any{"id": m, "object": "model", "created": 1700000000, "owned_by": "library"}
		if extra != "" {
			var more map[string]any
			_ = json.Unmarshal([]byte("{"+extra+"}"), &more)
			for k, v := range more {
				entry[k] = v
			}
		}
		data = append(data, entry)
	}
	writeJSON(w, map[string]any{"object": "list", "data": data})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-Id", "fake-req-1")
	_ = json.NewEncoder(w).Encode(v)
}

// drop closes the connection under the response without answering.
// switchProtocols answers 101 on the raw connection and holds it until the other side closes it.
func switchProtocols(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: fake\r\n\r\n")
	_, _ = io.Copy(io.Discard, conn)
}

func drop(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		return
	}
	conn, _, err := hj.Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// streamer writes SSE events, stalling or breaking where the step says.
type streamer struct {
	w     http.ResponseWriter
	r     *http.Request
	step  Step
	count int
}

// send writes one event; it returns false when the stream should stop.
func (s *streamer) send(event, data string) bool {
	if s.step.BreakAfter > 0 && s.count >= s.step.BreakAfter {
		drop(s.w)
		return false
	}
	if s.step.StallAfter > 0 && s.count == s.step.StallAfter {
		select {
		case <-time.After(s.step.StallFor):
		case <-s.r.Context().Done():
			return false
		}
	}
	if event != "" {
		fmt.Fprintf(s.w, "event: %s\n", event)
	}
	fmt.Fprintf(s.w, "data: %s\n\n", data)
	s.w.(http.Flusher).Flush()
	s.count++
	return true
}

func (f *Fake) streamChat(w http.ResponseWriter, r *http.Request, model string, body map[string]any, step Step, words []string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Request-Id", "fake-req-1")
	w.WriteHeader(http.StatusOK)
	includeUsage := false
	if so, ok := body["stream_options"].(map[string]any); ok {
		includeUsage, _ = so["include_usage"].(bool)
	}
	includeUsage = includeUsage && !step.NoUsage
	s := &streamer{w: w, r: r, step: step}
	usageField := ""
	if includeUsage {
		usageField = `,"usage":null`
	}
	chunk := func(delta, finish string) string {
		f := "null"
		if finish != "" {
			f = `"` + finish + `"`
		}
		return fmt.Sprintf(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[{"index":0,"delta":%s,"finish_reason":%s}]%s}`,
			model, delta, f, usageField)
	}
	if !s.send("", chunk(`{"role":"assistant","content":""}`, "")) {
		return
	}
	for _, word := range words {
		d, _ := json.Marshal(map[string]string{"content": word})
		if !s.send("", chunk(string(d), "")) {
			return
		}
	}
	if !s.send("", chunk(`{}`, "stop")) {
		return
	}
	if includeUsage {
		usage := fmt.Sprintf(`{"prompt_tokens":10,"completion_tokens":%d,"total_tokens":%d}`, len(words), 10+len(words))
		if step.Usage != "" {
			usage = step.Usage
		}
		u := fmt.Sprintf(`{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":%q,"choices":[],"usage":%s}`, model, usage)
		if !s.send("", u) {
			return
		}
	}
	s.send("", "[DONE]")
}

func (f *Fake) serveResponses(w http.ResponseWriter, r *http.Request, model string, body map[string]any, step Step, words []string) {
	text := strings.Join(words, "")
	resp := func(status string, withUsage bool) map[string]any {
		m := map[string]any{"id": "resp_1", "object": "response", "model": model, "status": status, "output": []any{}}
		if status == "completed" {
			m["output"] = []any{map[string]any{
				"type": "message", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": text}},
			}}
		}
		if withUsage {
			m["usage"] = step.usage(map[string]any{
				"input_tokens": 8, "output_tokens": len(words), "total_tokens": 8 + len(words),
				"output_tokens_details": map[string]any{"reasoning_tokens": 1},
			})
		}
		return m
	}
	if stream, _ := body["stream"].(bool); !stream {
		writeJSON(w, resp("completed", true))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	s := &streamer{w: w, r: r, step: step}
	enc := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	if !s.send("response.created", enc(map[string]any{"type": "response.created", "response": resp("in_progress", false)})) {
		return
	}
	for _, word := range words {
		if !s.send("response.output_text.delta", enc(map[string]any{"type": "response.output_text.delta", "delta": word})) {
			return
		}
	}
	s.send("response.completed", enc(map[string]any{"type": "response.completed", "response": resp("completed", !step.NoUsage)}))
}

// NewTLSFake starts a fake that serves HTTPS with httptest's certificate, valid for example.com and 127.0.0.1.
func NewTLSFake(models ...string) *Fake {
	f := &Fake{models: models, Words: []string{"Hel", "lo", "!"}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	return f
}

// CAPEM is the certificate a TLS fake serves, in PEM, for a client's CA file.
func (f *Fake) CAPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.Certificate().Raw})
}
