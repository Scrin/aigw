package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/sse"
)

// body is a parsed request: its fields as raw JSON, kept to pass through untouched, and what aigw reads from them.
type body struct {
	op  string
	raw map[string]json.RawMessage
}

// interpreted are the request's top-level fields aigw reads itself. Go's JSON decoding matches field names whatever
// their case, and backends differ, so a request with "stream" and "Stream" could mean one thing to aigw and another to
// the backend: streaming past metering, say. Such fields must be written exactly.
var interpreted = []string{
	"model", "stream", "stream_options", "usage", "messages", "input", "instructions", "tools",
	"temperature", "top_p", "seed", "frequency_penalty", "presence_penalty", "max_tokens", "max_completion_tokens",
	"max_output_tokens", "stop", "n", "reasoning_effort", "reasoning", "response_format", "text",
	"previous_response_id", "encoding_format",
}

// checkFields refuses a field written as one aigw reads in another case, and a stream flag that isn't a boolean,
// which backends may read more leniently than aigw.
func checkFields(raw map[string]json.RawMessage) *api.Error {
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		for _, want := range interpreted {
			if k != want && strings.EqualFold(k, want) {
				return api.Errorf(api.ErrBadRequest, "invalid_field", fmt.Sprintf("the field %q must be written %q", k, want))
			}
		}
	}
	if v, ok := raw["stream"]; ok {
		switch string(bytes.TrimSpace(v)) {
		case "true", "false", "null":
		default:
			return api.Errorf(api.ErrBadRequest, "invalid_stream", `"stream" must be true or false`)
		}
	}
	return nil
}

// Parse reads an inference request: a JSON object with a model.
func (inbound) Parse(ep api.Endpoint, b []byte) (*api.Request, *api.Error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil || raw == nil {
		return nil, api.Errorf(api.ErrBadRequest, "invalid_json", "the request body isn't a JSON object")
	}
	if err := checkFields(raw); err != nil {
		return nil, err
	}
	var model string
	if err := json.Unmarshal(raw["model"], &model); err != nil || model == "" {
		return nil, api.Errorf(api.ErrBadRequest, "missing_model", `the request has no "model"; name one as <backend>/<model>`)
	}
	req := &api.Request{API: Name, Endpoint: ep, Model: model, Body: &body{op: ep.Op, raw: raw}}
	var common struct {
		Stream           bool     `json:"stream"`
		Temperature      *float64 `json:"temperature"`
		TopP             *float64 `json:"top_p"`
		Seed             *int64   `json:"seed"`
		FrequencyPenalty *float64 `json:"frequency_penalty"`
		PresencePenalty  *float64 `json:"presence_penalty"`
	}
	_ = json.Unmarshal(b, &common)
	req.Stream = common.Stream
	req.Params = api.Params{
		Temperature: common.Temperature, TopP: common.TopP, Seed: common.Seed,
		FrequencyPenalty: common.FrequencyPenalty, PresencePenalty: common.PresencePenalty,
	}
	switch ep.Op {
	case opChat:
		parseChatParams(b, req)
	case opResponses:
		parseResponsesParams(b, req)
	case opEmbeddings:
		parseEmbeddingsParams(b, req)
	}
	return req, nil
}

func parseChatParams(b []byte, req *api.Request) {
	var c struct {
		StreamOptions *struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
		// Usage is OpenRouter's way of asking for usage, which its clients may still send.
		Usage *struct {
			Include bool `json:"include"`
		} `json:"usage"`
		MaxTokens           *int64          `json:"max_tokens"`
		MaxCompletionTokens *int64          `json:"max_completion_tokens"`
		Stop                json.RawMessage `json:"stop"`
		N                   *int64          `json:"n"`
		ReasoningEffort     string          `json:"reasoning_effort"`
		ResponseFormat      *struct {
			Type string `json:"type"`
		} `json:"response_format"`
	}
	_ = json.Unmarshal(b, &c)
	req.WantsUsage = (c.StreamOptions != nil && c.StreamOptions.IncludeUsage) || (c.Usage != nil && c.Usage.Include)
	req.Params.MaxTokens = c.MaxCompletionTokens
	if req.Params.MaxTokens == nil {
		req.Params.MaxTokens = c.MaxTokens
	}
	req.Params.StopSequences = stopSequences(c.Stop)
	if c.N != nil && *c.N != 1 {
		req.Params.ChoiceCount = c.N
	}
	req.Params.ReasoningLevel = c.ReasoningEffort
	if c.ResponseFormat != nil {
		req.Params.OutputType = outputType(c.ResponseFormat.Type)
	}
}

// stopSequences reads stop, a string or a list of strings.
func stopSequences(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var many []string
	_ = json.Unmarshal(raw, &many)
	return many
}

func outputType(t string) string {
	switch t {
	case "json_object", "json_schema":
		return "json"
	case "text":
		return "text"
	}
	return ""
}

// Prepare names the backend's model and, for a stream that should report usage, asks for it.
func (outbound) Prepare(req *api.Request, backendModel string, o api.PrepareOptions) ([]byte, bool, error) {
	b := req.Body.(*body)
	out := make(map[string]json.RawMessage, len(b.raw))
	for k, v := range b.raw {
		out[k] = v
	}
	model, _ := json.Marshal(backendModel)
	out["model"] = model
	injected := false
	if b.op == opChat && req.Stream && o.InjectStreamUsage {
		opts := map[string]json.RawMessage{}
		if raw, ok := b.raw["stream_options"]; ok && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			if err := json.Unmarshal(raw, &opts); err != nil {
				opts = map[string]json.RawMessage{}
			}
		}
		opts["include_usage"] = json.RawMessage("true")
		out["stream_options"], _ = json.Marshal(opts)
		injected = !req.WantsUsage
	}
	enc, err := json.Marshal(out)
	return enc, injected, err
}

// SpanAttributes are openai.api.type for chat completions and responses.
func (outbound) SpanAttributes(req *api.Request) []attribute.KeyValue {
	switch req.Endpoint.Op {
	case opChat:
		return []attribute.KeyValue{attribute.String("openai.api.type", "chat_completions")}
	case opResponses:
		return []attribute.KeyValue{attribute.String("openai.api.type", "responses")}
	}
	return nil
}

// chatUsage is OpenAI's usage report. prompt_tokens already includes cached tokens, read and written, and
// completion_tokens reasoning tokens, as the conventions count them. cache_write_tokens and the cost fields are
// OpenRouter's.
type chatUsage struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	usageCost
}

func (u *chatUsage) usage() *api.Usage {
	if u == nil {
		return nil
	}
	out := &api.Usage{Input: u.PromptTokens, Output: u.CompletionTokens}
	if d := u.PromptTokensDetails; d != nil {
		out.CacheRead, out.CacheWrite = d.CachedTokens, d.CacheWriteTokens
	}
	if d := u.CompletionTokensDetails; d != nil {
		out.Reasoning = d.ReasoningTokens
	}
	return sane(out)
}

// sane returns usage that a backend could have reported, or nil: a negative count means the report is broken, and
// counters can't go down.
func sane(u *api.Usage) *api.Usage {
	if u.Input < 0 || u.Output < 0 || u.CacheRead < 0 || u.CacheWrite < 0 || u.Reasoning < 0 {
		return nil
	}
	return u
}

type toolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatMessage struct {
	Role             string          `json:"role"`
	Content          json.RawMessage `json:"content"`
	ReasoningContent string          `json:"reasoning_content"`
	Reasoning        string          `json:"reasoning"`
	Refusal          string          `json:"refusal"`
	ToolCalls        []toolCall      `json:"tool_calls"`
}

type chatChoice struct {
	Index        int          `json:"index"`
	FinishReason *string      `json:"finish_reason"`
	Message      *chatMessage `json:"message"`
	Delta        *chatMessage `json:"delta"`
}

type chatResponse struct {
	ID      string       `json:"id"`
	Model   string       `json:"model"`
	Choices []chatChoice `json:"choices"`
	Usage   *chatUsage   `json:"usage"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// chatObserver reads a chat completion or its stream.
type chatObserver struct {
	capture bool
	obs     api.Observation
	// choices accumulate a stream's output per choice, when capturing.
	choices map[int]*accum
	order   []int
}

type accum struct {
	role      string
	text      strings.Builder
	reasoning strings.Builder
	calls     map[int]*toolCall
	callOrder []int
	finish    string
}

func (o *chatObserver) Body(b []byte) {
	var r chatResponse
	if json.Unmarshal(b, &r) != nil {
		return
	}
	o.obs.ResponseID, o.obs.ResponseModel = r.ID, r.Model
	o.obs.Usage = r.Usage.usage()
	if r.Usage != nil {
		o.obs.ProviderCost = r.Usage.provider()
	}
	for _, c := range r.Choices {
		if c.FinishReason != nil {
			o.obs.FinishReasons = append(o.obs.FinishReasons, *c.FinishReason)
		}
		if o.capture && c.Message != nil {
			a := o.choice(c.Index)
			if c.Message.Role != "" {
				a.role = c.Message.Role
			}
			a.text.WriteString(textOf(c.Message.Content))
			a.reasoning.WriteString(c.Message.ReasoningContent + c.Message.Reasoning)
			for i, tc := range c.Message.ToolCalls {
				a.addCall(i, tc)
			}
			if c.FinishReason != nil {
				a.finish = *c.FinishReason
			}
		}
	}
}

func (o *chatObserver) choice(i int) *accum {
	if o.choices == nil {
		o.choices = map[int]*accum{}
	}
	a, ok := o.choices[i]
	if !ok {
		a = &accum{role: "assistant", calls: map[int]*toolCall{}}
		o.choices[i] = a
		o.order = append(o.order, i)
	}
	return a
}

func (a *accum) addCall(i int, tc toolCall) {
	c, ok := a.calls[i]
	if !ok {
		c = &toolCall{}
		a.calls[i] = c
		a.callOrder = append(a.callOrder, i)
	}
	if tc.ID != "" {
		c.ID = tc.ID
	}
	if tc.Function.Name != "" {
		c.Function.Name = tc.Function.Name
	}
	c.Function.Arguments += tc.Function.Arguments
}

func (o *chatObserver) Event(ev sse.Event) api.EventInfo {
	data := bytes.TrimSpace(ev.Data)
	if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
		return api.EventInfo{}
	}
	var r chatResponse
	if json.Unmarshal(data, &r) != nil {
		return api.EventInfo{}
	}
	if r.Error != nil {
		o.obs.ErrorMessage = r.Error.Message
	}
	if r.ID != "" {
		o.obs.ResponseID = r.ID
	}
	if r.Model != "" {
		o.obs.ResponseModel = r.Model
	}
	var info api.EventInfo
	if r.Usage != nil {
		o.obs.Usage = r.Usage.usage()
		o.obs.ProviderCost = r.Usage.provider()
		info.Usage = true
	}
	for _, c := range r.Choices {
		if d := c.Delta; d != nil {
			text := textOf(d.Content)
			if text != "" || d.ReasoningContent != "" || d.Reasoning != "" || d.Refusal != "" || len(d.ToolCalls) > 0 {
				info.Content = true
			}
			if o.capture {
				a := o.choice(c.Index)
				if d.Role != "" {
					a.role = d.Role
				}
				a.text.WriteString(text + d.Refusal)
				a.reasoning.WriteString(d.ReasoningContent + d.Reasoning)
				for _, tc := range d.ToolCalls {
					a.addCall(tc.Index, tc)
				}
			}
		}
		if c.FinishReason != nil && *c.FinishReason != "" {
			o.obs.FinishReasons = append(o.obs.FinishReasons, *c.FinishReason)
			if o.capture {
				o.choice(c.Index).finish = *c.FinishReason
			}
		}
	}
	return info
}

func (o *chatObserver) Result() api.Observation {
	out := o.obs
	if o.capture {
		for _, i := range o.order {
			a := o.choices[i]
			m := api.Message{Role: a.role, FinishReason: a.finish}
			if r := a.reasoning.String(); r != "" {
				m.Parts = append(m.Parts, api.Part{Type: "reasoning", Content: r})
			}
			if t := a.text.String(); t != "" {
				m.Parts = append(m.Parts, api.Part{Type: "text", Content: t})
			}
			for _, ci := range a.callOrder {
				c := a.calls[ci]
				m.Parts = append(m.Parts, api.Part{Type: "tool_call", ID: c.ID, Name: c.Function.Name, Arguments: jsonOrString(c.Function.Arguments)})
			}
			if m.Parts == nil {
				m.Parts = []api.Part{}
			}
			out.Output = append(out.Output, m)
		}
	}
	return out
}

// textOf reads a message's content: a string, or a list of parts whose text is joined.
func textOf(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		return b.String()
	}
	return ""
}

// jsonOrString returns arguments as parsed JSON when they are, else as the string.
func jsonOrString(s string) any {
	var v any
	if s != "" && json.Unmarshal([]byte(s), &v) == nil {
		return v
	}
	return s
}

// chatPresenter rewrites the model, holds back usage the client didn't ask for, and writes costs into usage objects.
type chatPresenter struct {
	model     string
	hideUsage bool
	costs
}

func (p *chatPresenter) Body(b []byte) []byte {
	if p.model == "" && !p.active() {
		return b
	}
	return p.rewriteObject(b, p.model, false)
}

func (p *chatPresenter) Event(ev sse.Event) ([]sse.Event, api.PresentInfo) {
	data := bytes.TrimSpace(ev.Data)
	if !ev.HasData || len(data) == 0 || data[0] != '{' {
		return []sse.Event{ev}, api.PresentInfo{}
	}
	var chunk struct {
		Choices json.RawMessage `json:"choices"`
		Usage   json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(data, &chunk) != nil {
		return []sse.Event{ev}, api.PresentInfo{}
	}
	hasUsage := len(chunk.Usage) > 0 && !bytes.Equal(chunk.Usage, []byte("null"))
	if p.hideUsage && hasUsage && bytes.Equal(bytes.TrimSpace(chunk.Choices), []byte("[]")) {
		return nil, api.PresentInfo{DroppedUsage: true}
	}
	dropUsage := p.hideUsage && len(chunk.Usage) > 0
	costsToWrite := hasUsage && p.active()
	if p.model == "" && !dropUsage && !costsToWrite {
		return []sse.Event{ev}, api.PresentInfo{}
	}
	out := ev
	out.Data = p.rewriteObject(data, p.model, dropUsage)
	return []sse.Event{out}, api.PresentInfo{}
}

// chatContent converts the messages and tools into the conventions' structure.
func chatContent(b *body) api.Content {
	var c api.Content
	var msgs []struct {
		Role       string          `json:"role"`
		Name       string          `json:"name"`
		Content    json.RawMessage `json:"content"`
		ToolCalls  []toolCall      `json:"tool_calls"`
		ToolCallID string          `json:"tool_call_id"`
	}
	_ = json.Unmarshal(b.raw["messages"], &msgs)
	for _, m := range msgs {
		msg := api.Message{Role: m.Role, Name: m.Name}
		if m.Role == "tool" {
			msg.Parts = append(msg.Parts, api.Part{Type: "tool_call_response", ID: m.ToolCallID, Response: textOf(m.Content)})
		} else {
			msg.Parts = append(msg.Parts, contentParts(m.Content)...)
		}
		for _, tc := range m.ToolCalls {
			msg.Parts = append(msg.Parts, api.Part{Type: "tool_call", ID: tc.ID, Name: tc.Function.Name, Arguments: jsonOrString(tc.Function.Arguments)})
		}
		if msg.Parts == nil {
			msg.Parts = []api.Part{}
		}
		c.Input = append(c.Input, msg)
	}
	c.Tools = toolDefinitions(b.raw["tools"])
	return c
}

// contentParts converts a message's content: a string, or a list of text, image and audio parts.
func contentParts(raw json.RawMessage) []api.Part {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return []api.Part{{Type: "text", Content: s}}
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
		InputAudio *struct {
			Format string `json:"format"`
		} `json:"input_audio"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	out := make([]api.Part, 0, len(parts))
	for _, p := range parts {
		switch {
		case p.Type == "text" || p.Type == "input_text" || p.Type == "output_text":
			out = append(out, api.Part{Type: "text", Content: p.Text})
		case p.ImageURL != nil:
			out = append(out, api.Part{Type: "uri", Content: p.ImageURL.URL, MIMEType: mimeOf(p.ImageURL.URL, "image/*")})
		case p.InputAudio != nil:
			out = append(out, api.Part{Type: "blob", MIMEType: "audio/" + p.InputAudio.Format})
		default:
			out = append(out, api.Part{Type: p.Type})
		}
	}
	return out
}

// mimeOf reads a data: URI's MIME type.
func mimeOf(uri, fallback string) string {
	if rest, ok := strings.CutPrefix(uri, "data:"); ok {
		if mt, _, ok := strings.Cut(rest, ";"); ok && mt != "" {
			return mt
		}
	}
	return fallback
}

// toolDefinitions converts tool definitions: functions with a name, description and parameters.
func toolDefinitions(raw json.RawMessage) []any {
	if len(raw) == 0 {
		return nil
	}
	var tools []struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
		Function    *struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &tools) != nil {
		return nil
	}
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		d := map[string]any{"type": t.Type}
		name, desc, params := t.Name, t.Description, t.Parameters
		if f := t.Function; f != nil {
			name, desc, params = f.Name, f.Description, f.Parameters
		}
		if name != "" {
			d["name"] = name
		}
		if desc != "" {
			d["description"] = desc
		}
		if len(params) > 0 {
			var p any
			if json.Unmarshal(params, &p) == nil {
				d["parameters"] = p
			}
		}
		out = append(out, d)
	}
	return out
}

// Content dispatches to the endpoint's conversion.
func (outbound) Content(req *api.Request) api.Content {
	b := req.Body.(*body)
	switch b.op {
	case opChat:
		return chatContent(b)
	case opResponses:
		return responsesContent(b)
	case opEmbeddings:
		return embeddingsContent(b)
	}
	return api.Content{}
}

// NewObserver dispatches to the endpoint's observer.
func (outbound) NewObserver(req *api.Request, capture bool) api.Observer {
	switch req.Endpoint.Op {
	case opResponses:
		return &responsesObserver{capture: capture}
	case opEmbeddings:
		return &embeddingsObserver{}
	}
	return &chatObserver{capture: capture}
}

// NewPresenter dispatches to the endpoint's presenter.
func (inbound) NewPresenter(req *api.Request, o api.PresentOptions) api.Presenter {
	hide := !req.WantsUsage && !o.ForwardUsage
	c := costs{hide: o.HideCosts}
	switch req.Endpoint.Op {
	case opResponses:
		return &responsesPresenter{model: o.ResponseModel, costs: c}
	case opEmbeddings:
		return &chatPresenter{model: o.ResponseModel, costs: c}
	}
	return &chatPresenter{model: o.ResponseModel, hideUsage: hide && req.Stream, costs: c}
}
