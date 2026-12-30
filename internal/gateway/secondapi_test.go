package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/api/openai"
	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/sse"
	"github.com/Scrin/aigw/internal/testutil"
)

// echo is a made-up API that exists only in tests, to prove the core serves an API that isn't OpenAI's. Clients send
// {"model", "text", "stream"} to POST /echo/v1/say with their token in X-Echo-Key, and get {"reply"} back, or a stream
// of {"delta"} events. No backend speaks it, so it reaches backends only through a translator.
type echo struct{}

type echoBody struct {
	Model  string `json:"model"`
	Text   string `json:"text"`
	Stream bool   `json:"stream"`
}

func (echo) Name() string             { return "echo" }
func (e echo) Inbound() api.Inbound   { return e }
func (e echo) Outbound() api.Outbound { return echoOut{} }

func (echo) Endpoints() []api.Endpoint {
	return []api.Endpoint{{Name: "echo_say", Method: http.MethodPost, Path: "/echo/v1/say", Kind: api.KindInference, Operation: api.OpChat, Op: "say"}}
}

func (echo) Credential(r *http.Request) auth.Credential {
	if k := r.Header.Get("X-Echo-Key"); k != "" {
		return auth.Credential{Scheme: auth.SchemeBearer, Token: k}
	}
	return auth.Credential{}
}

func (echo) Parse(ep api.Endpoint, b []byte) (*api.Request, *api.Error) {
	var e echoBody
	if json.Unmarshal(b, &e) != nil || e.Model == "" {
		return nil, api.Errorf(api.ErrBadRequest, "bad", "want {model, text}")
	}
	return &api.Request{API: "echo", Endpoint: ep, Model: e.Model, Stream: e.Stream, WantsUsage: true, Body: &e}, nil
}

func (echo) WriteError(w http.ResponseWriter, e *api.Error, _ string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(map[string]string{"echo_error": e.Message})
}

func (echo) WriteModels(w http.ResponseWriter, _ []api.ListedModel) {
	w.WriteHeader(http.StatusNotFound)
}

func (echo) WriteModel(w http.ResponseWriter, _ api.ListedModel) { w.WriteHeader(http.StatusNotFound) }

func (echo) NewPresenter(*api.Request, api.PresentOptions) api.Presenter { return echoPresenter{} }

type echoPresenter struct{}

func (echoPresenter) Body(b []byte) []byte { return b }
func (echoPresenter) SetCost(*api.Cost)    {}
func (echoPresenter) Event(ev sse.Event) ([]sse.Event, api.PresentInfo) {
	return []sse.Event{ev}, api.PresentInfo{}
}

// echoOut is the outbound side no backend in these tests speaks.
type echoOut struct{}

func (echoOut) Provider() string                            { return "echo" }
func (echoOut) Path(api.Endpoint) string                    { return "/say" }
func (echoOut) ModelsPath() string                          { return "/models" }
func (echoOut) ParseModels([]byte) ([]api.ModelInfo, error) { return nil, nil }
func (echoOut) Prepare(req *api.Request, m string, _ api.PrepareOptions) ([]byte, bool, error) {
	e := *req.Body.(*echoBody)
	e.Model = m
	b, err := json.Marshal(e)
	return b, false, err
}
func (echoOut) Content(*api.Request) api.Content                 { return api.Content{} }
func (echoOut) NewObserver(*api.Request, bool) api.Observer      { return nil }
func (echoOut) SpanAttributes(*api.Request) []attribute.KeyValue { return nil }

// echoToOpenAI translates echo requests into OpenAI chat completions and the answers back.
type echoToOpenAI struct{}

func (echoToOpenAI) From() string { return "echo" }
func (echoToOpenAI) To() string   { return openai.Name }

func (echoToOpenAI) Request(req *api.Request) (string, []byte, error) {
	var e echoBody
	if err := json.Unmarshal(req.Raw, &e); err != nil {
		return "", nil, err
	}
	b, err := json.Marshal(map[string]any{
		"model": e.Model, "stream": e.Stream, "messages": []any{map[string]any{"role": "user", "content": e.Text}},
	})
	return "chat_completions", b, err
}

func (echoToOpenAI) Body(b []byte) ([]byte, error) {
	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(b, &r); err != nil || len(r.Choices) == 0 {
		return nil, fmt.Errorf("no choices: %w", err)
	}
	return json.Marshal(map[string]string{"reply": r.Choices[0].Message.Content})
}

func (echoToOpenAI) Events(ev sse.Event) ([]sse.Event, error) {
	if bytes.Equal(ev.Data, []byte("[DONE]")) {
		return []sse.Event{{Name: "done", Data: []byte("{}"), HasData: true}}, nil
	}
	var c struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(ev.Data, &c); err != nil {
		return nil, nil //nolint:nilerr // events that aren't chunks carry nothing to translate
	}
	if len(c.Choices) == 0 || c.Choices[0].Delta.Content == "" {
		return nil, nil
	}
	d, _ := json.Marshal(map[string]string{"delta": c.Choices[0].Delta.Content})
	return []sse.Event{{Name: "delta", Data: d, HasData: true}}, nil
}

func echoRequest(h *harness, body string) *http.Response {
	h.t.Helper()
	return h.do("POST", "/echo/v1/say", "", body, map[string]string{"X-Echo-Key": tokenAgent})
}

func TestSecondAPIWithoutATranslator(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{modules: []api.Module{openai.New(), echo{}}}, map[string]*testutil.Fake{"alpha": fake})
	resp := echoRequest(h, `{"model":"alpha/m1","text":"hi"}`)
	body := readBody(t, resp)
	if resp.StatusCode != 400 || !strings.Contains(body, "echo_error") || !strings.Contains(body, "doesn't speak the echo API") {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
	if v := h.metric("aigw_request_rejections_total", map[string]string{"reason": "no_translator", "aigw_api": "echo_say"}); v != 1 {
		t.Errorf("no_translator rejections: %v", v)
	}
	// Its own credential, in its own header, through the shared authentication.
	resp = h.do("POST", "/echo/v1/say", "", `{"model":"alpha/m1"}`, map[string]string{"X-Echo-Key": "aigw_wrong"})
	if body := readBody(t, resp); resp.StatusCode != 401 || !strings.Contains(body, "echo_error") {
		t.Errorf("wrong key: %d %s", resp.StatusCode, body)
	}
}

func TestSecondAPIThroughATranslator(t *testing.T) {
	fake := testutil.NewFake("m1")
	defer fake.Close()
	h := newHarness(t, harnessOptions{modules: []api.Module{openai.New(), echo{}}, translators: []api.Translator{echoToOpenAI{}}},
		map[string]*testutil.Fake{"alpha": fake})

	resp := echoRequest(h, `{"model":"alpha/m1","text":"hi"}`)
	body := readBody(t, resp)
	if resp.StatusCode != 200 || decode(t, body)["reply"] != "Hello!" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	got := fake.Last()
	if got.Path != "/v1/chat/completions" || got.Body["model"] != "m1" {
		t.Errorf("the backend got %s %v", got.Path, got.Body)
	}

	resp = echoRequest(h, `{"model":"alpha/m1","text":"hi","stream":true}`)
	stream := readBody(t, resp)
	if !strings.Contains(stream, "event: delta") || !strings.Contains(stream, "event: done") {
		t.Errorf("stream: %s", stream)
	}
	if so, _ := fake.Last().Body["stream_options"].(map[string]any); so["include_usage"] != true {
		t.Error("the backend's own API's usage request wasn't made")
	}
	waitFor(t, "both calls", func() bool {
		return h.metric("aigw_requests_total", map[string]string{"aigw_api": "echo_say", "outcome": "ok"}) == 2
	})
	// Observed on the backend's side, in OpenAI's terms, whatever the client spoke.
	if v := h.metric("gen_ai_client_inference_usage_input_tokens_total", map[string]string{"aigw_api": "echo_say", "gen_ai_provider_name": "openai"}); v != 20 {
		t.Errorf("input tokens %v", v)
	}
}

// TestCoreImportsNoModule keeps the core API-neutral: gateway, router, backend and auth may import no API module, and
// the core never imports Prometheus, nor the web UI's live view or API: it reports to them through internal/observe.
// Nor does it import the store: it's given the store's state as a function.
func TestCoreImportsNoModule(t *testing.T) {
	for _, dir := range []string{"../gateway", "../router", "../backend", "../auth", "../api"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), f, src, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range parsed.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if strings.HasPrefix(path, "github.com/Scrin/aigw/internal/api/") {
					t.Errorf("%s imports the API module %s", f, path)
				}
				if strings.HasPrefix(path, "github.com/prometheus/") {
					t.Errorf("%s imports Prometheus (%s); report through internal/observe", f, path)
				}
				for _, ui := range []string{"internal/live", "internal/webapi", "internal/webui"} {
					if path == "github.com/Scrin/aigw/"+ui {
						t.Errorf("%s imports the web UI's %s; report through internal/observe", f, ui)
					}
				}
				if path == "github.com/Scrin/aigw/internal/store" || strings.HasPrefix(path, "github.com/Scrin/aigw/internal/store/") {
					t.Errorf("%s imports the store (%s); take its state as a function", f, path)
				}
				if path == "github.com/Scrin/aigw/internal/clients" {
					t.Errorf("%s imports the client directory; take the set in force as a function", f)
				}
				if path == "github.com/Scrin/aigw/internal/spend" {
					t.Errorf("%s imports the spending ledger; take it as gateway.Spending", f)
				}
			}
		}
	}
}
