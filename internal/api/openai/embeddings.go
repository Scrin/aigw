package openai

import (
	"encoding/json"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/sse"
)

func parseEmbeddingsParams(b []byte, req *api.Request) {
	var e struct {
		EncodingFormat string `json:"encoding_format"`
	}
	_ = json.Unmarshal(b, &e)
	if e.EncodingFormat != "" {
		req.Params.EncodingFormats = []string{e.EncodingFormat}
	}
	req.Stream = false
}

// embeddingsObserver reads an embeddings response's model and usage.
type embeddingsObserver struct {
	obs api.Observation
}

func (o *embeddingsObserver) Body(b []byte) {
	var r struct {
		Model string `json:"model"`
		Usage *struct {
			PromptTokens int64 `json:"prompt_tokens"`
			usageCost
		} `json:"usage"`
	}
	if json.Unmarshal(b, &r) != nil {
		return
	}
	o.obs.ResponseModel = r.Model
	if r.Usage != nil {
		o.obs.Usage = sane(&api.Usage{Input: r.Usage.PromptTokens})
		o.obs.ProviderCost = r.Usage.provider()
	}
}

func (o *embeddingsObserver) Event(sse.Event) api.EventInfo { return api.EventInfo{} }
func (o *embeddingsObserver) Result() api.Observation       { return o.obs }

// embeddingsContent is empty: the conventions define no content attributes for embeddings.
func embeddingsContent(*body) api.Content { return api.Content{} }
