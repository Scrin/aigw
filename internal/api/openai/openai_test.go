package openai

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/sse"
)

func endpoint(op string) api.Endpoint {
	for _, ep := range allEndpoints() {
		if ep.Op == op {
			return ep
		}
	}
	return api.Endpoint{Op: op}
}

func allEndpoints() []api.Endpoint {
	return append(inbound{}.Endpoints(),
		api.Endpoint{Name: "openai_responses", Op: opResponses, Kind: api.KindInference, Operation: api.OpChat},
		api.Endpoint{Name: "openai_embeddings", Op: opEmbeddings, Kind: api.KindInference, Operation: api.OpEmbeddings})
}

func parse(t *testing.T, op, body string) *api.Request {
	t.Helper()
	req, err := inbound{}.Parse(endpoint(op), []byte(body))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return req
}

func TestParseChat(t *testing.T) {
	req := parse(t, opChat, `{"model":"alpha/m","stream":true,"stream_options":{"include_usage":true},"temperature":0.5,
		"max_completion_tokens":100,"stop":"END","n":2,"seed":7,"reasoning_effort":"low","response_format":{"type":"json_schema"},
		"messages":[{"role":"user","content":"hi"}]}`)
	p := req.Params
	if req.Model != "alpha/m" || !req.Stream || !req.WantsUsage || *p.Temperature != 0.5 || *p.MaxTokens != 100 ||
		p.StopSequences[0] != "END" || *p.ChoiceCount != 2 || *p.Seed != 7 || p.ReasoningLevel != "low" || p.OutputType != "json" {
		t.Errorf("%+v %+v", req, p)
	}
	for _, bad := range []string{`[]`, `{"messages":[]}`, `{"model":""}`, `nope`} {
		if _, err := (inbound{}).Parse(endpoint(opChat), []byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestPrepare(t *testing.T) {
	req := parse(t, opChat, `{"model":"alpha/m","stream":true,"stream_options":{"other":1},"messages":[],"custom_field":{"a":1}}`)
	b, injected, err := outbound{}.Prepare(req, "m", api.PrepareOptions{InjectStreamUsage: true})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	_ = json.Unmarshal(b, &got)
	so := got["stream_options"].(map[string]any)
	if got["model"] != "m" || so["include_usage"] != true || so["other"] != float64(1) || got["custom_field"] == nil || !injected {
		t.Errorf("%s %v", b, injected)
	}
	req = parse(t, opChat, `{"model":"alpha/m","messages":[]}`)
	b, injected, _ = outbound{}.Prepare(req, "m", api.PrepareOptions{InjectStreamUsage: true})
	if strings.Contains(string(b), "stream_options") || injected {
		t.Errorf("a non-stream request got stream_options: %s", b)
	}
}

func TestChatObserverAndPresenter(t *testing.T) {
	req := parse(t, opChat, `{"model":"alpha/m","stream":true,"messages":[]}`)
	o := outbound{}.NewObserver(req, true)
	p := inbound{}.NewPresenter(req, api.PresentOptions{ResponseModel: "alpha/m"})
	events := []string{
		`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}],"usage":null}`,
		`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"content":"Hi"},"finish_reason":null}],"usage":null}`,
		`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"t1","function":{"name":"f","arguments":"{\"a\":"}}]},"finish_reason":null}],"usage":null}`,
		`{"id":"c1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}],"usage":null}`,
		`{"id":"c1","model":"m","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":1},"completion_tokens_details":{"reasoning_tokens":2}}}`,
		`[DONE]`,
	}
	var shown []string
	contents := 0
	for _, e := range events {
		ev := sse.Event{Data: []byte(e), HasData: true}
		if o.Event(ev).Content {
			contents++
		}
		out, info := p.Event(ev)
		for _, x := range out {
			shown = append(shown, string(x.Data))
		}
		if strings.Contains(e, `"choices":[]`) && !info.DroppedUsage {
			t.Error("the usage chunk wasn't held back")
		}
	}
	if contents != 3 {
		t.Errorf("%d content events", contents)
	}
	if len(shown) != 5 || shown[4] != "[DONE]" {
		t.Errorf("shown %v", shown)
	}
	for _, s := range shown[:4] {
		if !strings.Contains(s, `"model":"alpha/m"`) || strings.Contains(s, `"usage"`) {
			t.Errorf("presented %s", s)
		}
	}
	r := o.Result()
	if r.ResponseID != "c1" || r.ResponseModel != "m" || r.Usage.Input != 3 || r.Usage.Output != 4 || r.Usage.CacheRead != 1 || r.Usage.Reasoning != 2 {
		t.Errorf("%+v %+v", r, r.Usage)
	}
	if len(r.FinishReasons) != 1 || r.FinishReasons[0] != "tool_calls" {
		t.Errorf("finish %v", r.FinishReasons)
	}
	if len(r.Output) != 1 || len(r.Output[0].Parts) != 2 || r.Output[0].Parts[1].Type != "tool_call" ||
		r.Output[0].Parts[1].Arguments.(map[string]any)["a"] != float64(1) || r.Output[0].FinishReason != "tool_calls" {
		t.Errorf("output %+v", r.Output)
	}
}

func TestChatContent(t *testing.T) {
	req := parse(t, opChat, `{"model":"a/m","messages":[
		{"role":"system","content":"be brief"},
		{"role":"user","content":[{"type":"text","text":"what's this?"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA"}}]},
		{"role":"assistant","content":null,"tool_calls":[{"id":"t1","type":"function","function":{"name":"look","arguments":"{\"x\":1}"}}]},
		{"role":"tool","tool_call_id":"t1","content":"a cat"}],
		"tools":[{"type":"function","function":{"name":"look","description":"looks","parameters":{"type":"object"}}}]}`)
	c := outbound{}.Content(req)
	if len(c.Input) != 4 || c.Input[0].Role != "system" || c.Input[1].Parts[1].Type != "uri" || c.Input[1].Parts[1].MIMEType != "image/png" {
		t.Errorf("%+v", c.Input)
	}
	if c.Input[2].Parts[0].Type != "tool_call" || c.Input[3].Parts[0].Type != "tool_call_response" || c.Input[3].Parts[0].Response != "a cat" {
		t.Errorf("%+v", c.Input[2:])
	}
	if len(c.Tools) != 1 || c.Tools[0].(map[string]any)["name"] != "look" {
		t.Errorf("tools %+v", c.Tools)
	}
}

func TestErrorsAndModels(t *testing.T) {
	w := httptest.NewRecorder()
	inbound{}.WriteError(w, api.Errorf(api.ErrNotFound, "model_not_found", "model x not found"), "")
	var e map[string]map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != 404 || e["error"]["type"] != "invalid_request_error" || e["error"]["code"] != "model_not_found" || e["error"]["message"] != "model x not found" {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	models, err := outbound{}.ParseModels([]byte(`{"object":"list","data":[{"id":"a","created":5,"owned_by":"x","extra":true},{"no":"id"}]}`))
	if err != nil || len(models) != 1 || models[0].ID != "a" {
		t.Fatalf("%+v %v", models, err)
	}
	if _, err := (outbound{}).ParseModels([]byte(`{"models":[]}`)); err == nil {
		t.Error("a list without data accepted")
	}
	w = httptest.NewRecorder()
	inbound{}.WriteModels(w, []api.ListedModel{{ID: "be/a", Backend: "be", Info: models[0], OwnedBy: "be"}})
	var list map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	entry := list["data"].([]any)[0].(map[string]any)
	if entry["id"] != "be/a" || entry["owned_by"] != "be" || entry["created"] != float64(5) || entry["extra"] != true {
		t.Errorf("%v", entry)
	}
}

func TestResponsesObserverAndPresenter(t *testing.T) {
	req := parse(t, opResponses, `{"model":"a/m","stream":true,"instructions":"be nice","input":[{"role":"user","content":"hi"}],"max_output_tokens":50,"reasoning":{"effort":"high"}}`)
	if *req.Params.MaxTokens != 50 || req.Params.ReasoningLevel != "high" {
		t.Errorf("%+v", req.Params)
	}
	c := outbound{}.Content(req)
	if len(c.System) != 1 || c.System[0].Content != "be nice" || len(c.Input) != 1 {
		t.Errorf("%+v", c)
	}
	o := outbound{}.NewObserver(req, true)
	p := inbound{}.NewPresenter(req, api.PresentOptions{ResponseModel: "a/m"})
	evs := []sse.Event{
		{Name: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"r1","model":"m","status":"in_progress"}}`), HasData: true},
		{Name: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","delta":"Hi"}`), HasData: true},
		{Name: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"r1","model":"m","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi"}]}],"usage":{"input_tokens":5,"output_tokens":2,"output_tokens_details":{"reasoning_tokens":1}}}}`), HasData: true},
	}
	content := 0
	for _, ev := range evs {
		if o.Event(ev).Content {
			content++
		}
		out, _ := p.Event(ev)
		if strings.Contains(string(ev.Data), `"response"`) && !strings.Contains(string(out[0].Data), `"model":"a/m"`) {
			t.Errorf("model not rewritten: %s", out[0].Data)
		}
	}
	r := o.Result()
	if content != 1 || r.ResponseID != "r1" || r.Usage.Input != 5 || r.Usage.Reasoning != 1 || r.FinishReasons[0] != "stop" || len(r.Output) != 1 || r.Output[0].Parts[0].Content != "Hi" {
		t.Errorf("%d %+v", content, r)
	}
}

func TestEmbeddings(t *testing.T) {
	req := parse(t, opEmbeddings, `{"model":"a/e","input":"hello","encoding_format":"float","stream":true}`)
	if req.Stream || req.Params.EncodingFormats[0] != "float" {
		t.Errorf("%+v", req)
	}
	o := outbound{}.NewObserver(req, false)
	o.Body([]byte(`{"model":"e","data":[],"usage":{"prompt_tokens":3}}`))
	if r := o.Result(); r.Usage.Input != 3 || r.ResponseModel != "e" {
		t.Errorf("%+v", r)
	}
}

func TestFieldsAigwReadsAreExact(t *testing.T) {
	for _, body := range []string{
		`{"model":"a/m","messages":[],"stream":true,"Stream":false}`,
		`{"model":"a/m","messages":[],"STREAM":true}`,
		`{"model":"a/m","messages":[],"ſtream":true}`, // Go folds the long s to s
		`{"model":"a/m","Model":"b/m","messages":[]}`,
		`{"model":"a/m","messages":[],"stream":1}`,
		`{"model":"a/m","messages":[],"stream":"true"}`,
	} {
		if _, err := (inbound{}).Parse(endpoint(opChat), []byte(body)); err == nil || err.Kind != api.ErrBadRequest {
			t.Errorf("accepted %s", body)
		}
	}
	for _, body := range []string{
		`{"model":"a/m","messages":[],"stream":null}`,
		`{"model":"a/m","messages":[],"Custom":1,"custom":2}`, // fields aigw doesn't read pass through as they are
	} {
		if _, err := (inbound{}).Parse(endpoint(opChat), []byte(body)); err != nil {
			t.Errorf("refused %s: %v", body, err)
		}
	}
}
