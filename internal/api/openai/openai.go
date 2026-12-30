// Package openai is aigw's OpenAI module: the OpenAI-compatible API on both sides, as clients speak it to aigw and
// as aigw speaks it to backends such as Ollama and vLLM.
package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/auth"
)

// Name is the API's name, as backends' apis: blocks and metrics name it.
const Name = "openai"

// Provider is the gen_ai.provider.name of calls through this API: the conventions name the telemetry format's
// flavour, which is OpenAI's whatever server answers.
const Provider = "openai"

// The endpoints' own names.
const (
	opChat       = "chat_completions"
	opEmbeddings = "embeddings"
	opResponses  = "responses"
)

// Module is the OpenAI module.
type Module struct{}

// New returns the OpenAI module.
func New() *Module { return &Module{} }

func (*Module) Name() string             { return Name }
func (m *Module) Inbound() api.Inbound   { return inbound{} }
func (m *Module) Outbound() api.Outbound { return outbound{} }

type inbound struct{}

type outbound struct{}

// Endpoints are the routes the module serves.
func (inbound) Endpoints() []api.Endpoint {
	return []api.Endpoint{
		{Name: "openai_chat_completions", Method: http.MethodPost, Path: "/v1/chat/completions", Kind: api.KindInference, Operation: api.OpChat, Op: opChat, MediaType: jsonType},
		{Name: "openai_responses", Method: http.MethodPost, Path: "/v1/responses", Kind: api.KindInference, Operation: api.OpChat, Op: opResponses, MediaType: jsonType},
		{
			Name: "openai_responses", Path: "/v1/responses/{rest...}", Kind: api.KindUnsupported,
			Explanation: "aigw doesn't serve stored responses yet: retrieving, deleting, cancelling and listing a response's input " +
				"items need to know which backend made it. previous_response_id works, as the model picks the same backend.",
		},
		{Name: "openai_embeddings", Method: http.MethodPost, Path: "/v1/embeddings", Kind: api.KindInference, Operation: api.OpEmbeddings, Op: opEmbeddings, MediaType: jsonType},
		{Name: "openai_models", Method: http.MethodGet, Path: "/v1/models", Kind: api.KindModels},
		{Name: "openai_models", Method: http.MethodGet, Path: "/v1/models/{id...}", Kind: api.KindModel},
	}
}

// Credential reads the Authorization header: Bearer or Basic.
func (inbound) Credential(r *http.Request) auth.Credential {
	return auth.FromAuthorization(r.Header.Get("Authorization"))
}

// errorType is the OpenAI error type for each kind.
var errorType = map[api.ErrorKind]string{
	api.ErrUnauthenticated: "authentication_error",
	api.ErrBadRequest:      "invalid_request_error",
	api.ErrTooLarge:        "invalid_request_error",
	api.ErrNotFound:        "invalid_request_error",
	api.ErrUnavailable:     "service_unavailable",
	api.ErrBadGateway:      "api_error",
	api.ErrTimeout:         "timeout",
	api.ErrMediaType:       "invalid_request_error",
	api.ErrQuota:           "insufficient_quota",
	api.ErrForbidden:       "permission_error",
}

// jsonType is the media type OpenAI's request bodies have.
const jsonType = "application/json"

// WriteError renders an error in OpenAI's shape: {"error": {"message", "type", "param", "code"}}.
func (inbound) WriteError(w http.ResponseWriter, e *api.Error, challenge string) {
	body := map[string]any{"error": map[string]any{
		"message": e.Message, "type": errorType[e.Kind], "param": nil, "code": nullable(e.Code),
	}}
	if challenge != "" {
		w.Header().Set("WWW-Authenticate", challenge)
	}
	writeJSON(w, e.Status, body)
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encoding the response failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

// WriteModels renders the model list: {"object": "list", "data": [...]}.
func (inbound) WriteModels(w http.ResponseWriter, models []api.ListedModel) {
	data := make([]map[string]any, 0, len(models))
	for _, m := range models {
		data = append(data, modelEntry(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// WriteModel renders one model.
func (inbound) WriteModel(w http.ResponseWriter, m api.ListedModel) {
	writeJSON(w, http.StatusOK, modelEntry(m))
}

// modelEntry is the backend's own entry with the prefixed ID, owned_by rewritten when asked, and the fields OpenAI's
// clients expect.
func modelEntry(m api.ListedModel) map[string]any {
	entry := map[string]any{}
	if m.Info.API == Name && len(m.Info.Raw) > 0 {
		_ = json.Unmarshal(m.Info.Raw, &entry)
	}
	entry["id"] = m.ID
	entry["object"] = "model"
	if _, ok := entry["created"]; !ok {
		entry["created"] = 0
	}
	if m.OwnedBy != "" {
		entry["owned_by"] = m.OwnedBy
	} else if _, ok := entry["owned_by"]; !ok {
		entry["owned_by"] = m.Backend
	}
	if m.HidePricing {
		delete(entry, "pricing")
	}
	if m.Pricing != nil {
		entry["pricing"] = pricing(m.Pricing)
	}
	return entry
}

// ModelsPath is where OpenAI-compatible servers list their models, under the base URL.
func (outbound) ModelsPath() string { return "/models" }

// ParseModels reads a model list: {"data": [{"id": …}, …]}.
func (outbound) ParseModels(body []byte) ([]api.ModelInfo, error) {
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("the model list isn't JSON: %w", err)
	}
	if list.Data == nil {
		return nil, errors.New(`the model list has no "data" array`)
	}
	out := make([]api.ModelInfo, 0, len(list.Data))
	for _, raw := range list.Data {
		var e struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &e); err != nil || e.ID == "" {
			continue
		}
		out = append(out, api.ModelInfo{ID: e.ID, API: Name, Raw: raw})
	}
	return out, nil
}

func (outbound) Provider() string { return Provider }

// Path is the upstream path of an endpoint.
func (outbound) Path(ep api.Endpoint) string {
	switch ep.Op {
	case opChat:
		return "/chat/completions"
	case opEmbeddings:
		return "/embeddings"
	case opResponses:
		return "/responses"
	}
	return ""
}
