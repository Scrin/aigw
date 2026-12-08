package openai

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/sse"
)

func parseResponsesParams(b []byte, req *api.Request) {
	var r struct {
		MaxOutputTokens    *int64 `json:"max_output_tokens"`
		PreviousResponseID string `json:"previous_response_id"`
		Reasoning          *struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
		Text *struct {
			Format *struct {
				Type string `json:"type"`
			} `json:"format"`
		} `json:"text"`
	}
	_ = json.Unmarshal(b, &r)
	req.Params.MaxTokens = r.MaxOutputTokens
	req.Params.PreviousResponseID = r.PreviousResponseID
	if r.Reasoning != nil {
		req.Params.ReasoningLevel = r.Reasoning.Effort
	}
	if r.Text != nil && r.Text.Format != nil {
		req.Params.OutputType = outputType(r.Text.Format.Type)
	}
	// The Responses API always reports usage in its response.completed event; nothing to ask for.
	req.WantsUsage = true
}

// responsesUsage is the Responses API's usage report; input_tokens includes cached tokens and output_tokens reasoning
// tokens.
type responsesUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens     int64 `json:"cached_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails *struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
	usageCost
}

func (u *responsesUsage) usage() *api.Usage {
	if u == nil {
		return nil
	}
	out := &api.Usage{Input: u.InputTokens, Output: u.OutputTokens}
	if d := u.InputTokensDetails; d != nil {
		out.CacheRead, out.CacheWrite = d.CachedTokens, d.CacheWriteTokens
	}
	if d := u.OutputTokensDetails; d != nil {
		out.Reasoning = d.ReasoningTokens
	}
	return sane(out)
}

type responseItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Output    json.RawMessage `json:"output"`
	Summary   []struct {
		Text string `json:"text"`
	} `json:"summary"`
}

type responseObject struct {
	ID                string          `json:"id"`
	Model             string          `json:"model"`
	Status            string          `json:"status"`
	Output            []responseItem  `json:"output"`
	Usage             *responsesUsage `json:"usage"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// responsesObserver reads a response or its stream; a stream's response.completed event carries the whole response,
// output and usage included.
type responsesObserver struct {
	capture bool
	obs     api.Observation
}

func (o *responsesObserver) take(r *responseObject) {
	if r.ID != "" {
		o.obs.ResponseID = r.ID
	}
	if r.Model != "" {
		o.obs.ResponseModel = r.Model
	}
	if u := r.Usage.usage(); u != nil {
		o.obs.Usage = u
		o.obs.ProviderCost = r.Usage.provider()
	}
	switch r.Status {
	case "completed":
		o.obs.FinishReasons = []string{"stop"}
	case "incomplete":
		reason := "incomplete"
		if r.IncompleteDetails != nil && r.IncompleteDetails.Reason != "" {
			reason = r.IncompleteDetails.Reason
		}
		o.obs.FinishReasons = []string{reason}
	case "failed":
		o.obs.FinishReasons = []string{"error"}
	}
	if r.Error != nil && r.Error.Message != "" {
		o.obs.ErrorMessage = r.Error.Message
	}
	if o.capture && len(r.Output) > 0 {
		o.obs.Output = outputMessages(r.Output, o.obs.FinishReasons)
	}
}

func (o *responsesObserver) Body(b []byte) {
	var r responseObject
	if json.Unmarshal(b, &r) == nil {
		o.take(&r)
	}
}

func (o *responsesObserver) Event(ev sse.Event) api.EventInfo {
	var e struct {
		Type     string          `json:"type"`
		Delta    json.RawMessage `json:"delta"`
		Response *responseObject `json:"response"`
		Message  string          `json:"message"`
		Error    *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(bytes.TrimSpace(ev.Data), &e) != nil {
		return api.EventInfo{}
	}
	typ := e.Type
	if typ == "" {
		typ = ev.Name
	}
	var info api.EventInfo
	if e.Response != nil {
		o.take(e.Response)
		info.Usage = e.Response.Usage != nil
	}
	switch {
	case strings.HasSuffix(typ, ".delta") && len(e.Delta) > 0 && !bytes.Equal(e.Delta, []byte(`""`)):
		info.Content = true
	case typ == "error":
		o.obs.ErrorMessage = e.Message
		if e.Error != nil {
			o.obs.ErrorMessage = e.Error.Message
		}
	}
	return info
}

func (o *responsesObserver) Result() api.Observation { return o.obs }

// outputMessages converts a response's output items: messages, function calls and reasoning, as one assistant message.
func outputMessages(items []responseItem, finish []string) []api.Message {
	m := api.Message{Role: "assistant", Parts: []api.Part{}}
	if len(finish) > 0 {
		m.FinishReason = finish[0]
	}
	for _, it := range items {
		switch it.Type {
		case "message":
			m.Parts = append(m.Parts, contentParts(it.Content)...)
		case "function_call":
			m.Parts = append(m.Parts, api.Part{Type: "tool_call", ID: it.CallID, Name: it.Name, Arguments: jsonOrString(it.Arguments)})
		case "reasoning":
			var b strings.Builder
			for _, s := range it.Summary {
				b.WriteString(s.Text)
			}
			if b.Len() > 0 {
				m.Parts = append(m.Parts, api.Part{Type: "reasoning", Content: b.String()})
			}
		}
	}
	return []api.Message{m}
}

// responsesContent converts instructions and input items into the conventions' structure.
func responsesContent(b *body) api.Content {
	var c api.Content
	var instructions string
	if json.Unmarshal(b.raw["instructions"], &instructions) == nil && instructions != "" {
		c.System = []api.Part{{Type: "text", Content: instructions}}
	}
	raw := b.raw["input"]
	var s string
	if json.Unmarshal(raw, &s) == nil {
		c.Input = []api.Message{{Role: "user", Parts: []api.Part{{Type: "text", Content: s}}}}
	} else {
		var items []responseItem
		_ = json.Unmarshal(raw, &items)
		for _, it := range items {
			switch it.Type {
			case "", "message":
				role := it.Role
				if role == "" {
					role = "user"
				}
				parts := contentParts(it.Content)
				if parts == nil {
					parts = []api.Part{}
				}
				c.Input = append(c.Input, api.Message{Role: role, Parts: parts})
			case "function_call":
				c.Input = append(c.Input, api.Message{Role: "assistant", Parts: []api.Part{{Type: "tool_call", ID: it.CallID, Name: it.Name, Arguments: jsonOrString(it.Arguments)}}})
			case "function_call_output":
				var out any = textOf(it.Output)
				c.Input = append(c.Input, api.Message{Role: "tool", Parts: []api.Part{{Type: "tool_call_response", ID: it.CallID, Response: out}}})
			}
		}
	}
	c.Tools = toolDefinitions(b.raw["tools"])
	return c
}

// responsesPresenter rewrites the model and writes costs into the usage, at the top of a response and inside the
// response events carry.
type responsesPresenter struct {
	model string
	costs
}

func (p *responsesPresenter) Body(b []byte) []byte {
	if p.model == "" && !p.active() {
		return b
	}
	return p.rewriteObject(b, p.model, false)
}

func (p *responsesPresenter) Event(ev sse.Event) ([]sse.Event, api.PresentInfo) {
	if (p.model == "" && !p.active()) || !bytes.Contains(ev.Data, []byte(`"response"`)) {
		return []sse.Event{ev}, api.PresentInfo{}
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(ev.Data, &m) != nil {
		return []sse.Event{ev}, api.PresentInfo{}
	}
	resp, ok := m["response"]
	if !ok {
		return []sse.Event{ev}, api.PresentInfo{}
	}
	nr := p.rewriteObject(resp, p.model, false)
	if bytes.Equal(nr, resp) {
		return []sse.Event{ev}, api.PresentInfo{}
	}
	m["response"] = nr
	out := ev
	enc, err := json.Marshal(m)
	if err != nil {
		return []sse.Event{ev}, api.PresentInfo{}
	}
	out.Data = enc
	return []sse.Event{out}, api.PresentInfo{}
}
