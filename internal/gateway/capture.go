package gateway

import (
	"encoding/json"
	"sort"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/config"
)

// The GenAI events, from the conventions.
const (
	eventDetails   = "gen_ai.client.inference.operation.details"
	eventException = "gen_ai.client.inference.exception"
)

// nameEvent names a GenAI event in OTLP's event name field, as the conventions ask, and in an event.name attribute
// too: some log stores, Loki behind the OpenTelemetry Collector among them, drop the field, and the attribute is what
// they can filter on.
func nameEvent(rec *otellog.Record, name string) {
	rec.SetEventName(name)
	rec.AddAttributes(attribute.String("event.name", name))
}

// contentAttr is one content attribute before it's recorded.
type contentAttr struct {
	key   string
	value any // JSON-able, in the conventions' structure
}

// recordContent records the call's content on its span and in its events, as its capture mode says, and emits the
// GenAI events log export asks for. Nothing a client sends changes the mode: it's the operator's decision.
func (c *call) recordContent(res api.Observation) {
	mode := c.mode
	var attrs []contentAttr
	if mode.Any() {
		content := c.out.Content(c.upReq)
		if len(content.System) > 0 {
			attrs = append(attrs, contentAttr{"gen_ai.system_instructions", content.System})
		}
		if len(content.Input) > 0 {
			attrs = append(attrs, contentAttr{"gen_ai.input.messages", content.Input})
		}
		if len(res.Output) > 0 {
			attrs = append(attrs, contentAttr{"gen_ai.output.messages", res.Output})
		}
		// Tool definitions sit outside the conventions' capture setting, but they're opt-in and can be large, so aigw
		// records them only with the rest of the content.
		if len(content.Tools) > 0 {
			attrs = append(attrs, contentAttr{"gen_ai.tool.definitions", content.Tools})
		}
	}
	maxBytes := int(c.g.cfg.Telemetry.CaptureContentMaxBytes)
	if mode.Spans() && len(attrs) > 0 {
		total, truncated := 0, false
		for _, a := range attrs {
			s, cut := capJSON(a.value, maxBytes)
			if cut {
				truncated = true
				c.g.obs.ContentTruncated("span")
			}
			total += len(s)
			c.span.SetAttributes(attribute.String(a.key, s))
		}
		if truncated {
			c.span.SetAttributes(attribute.Bool("aigw.content.truncated", true))
		}
		c.g.obs.ContentCaptured("span", total)
	}
	if !c.g.logsEnabled() {
		return
	}
	details := c.g.cfg.Telemetry.Logs.DetailsEvents == config.DetailsAlways || (mode.Events() && len(attrs) > 0)
	if details {
		var rec otellog.Record
		nameEvent(&rec, eventDetails)
		rec.SetSeverity(otellog.SeverityDebug)
		rec.SetSeverityText("DEBUG")
		rec.SetTimestamp(time.Now())
		rec.AddAttributes(c.genaiAttributes(res)...)
		if mode.Events() && len(attrs) > 0 {
			total, truncated := 0, false
			for _, a := range attrs {
				v, size, cut := capStructured(a.value, maxBytes)
				if cut {
					truncated = true
					c.g.obs.ContentTruncated("event")
				}
				total += size
				rec.AddAttributes(attribute.KeyValue{Key: attribute.Key(a.key), Value: v})
			}
			if truncated {
				rec.AddAttributes(attribute.Bool("aigw.content.truncated", true))
			}
			c.g.obs.ContentCaptured("event", total)
		}
		c.g.o.Telemetry.Events.Emit(c.spanCtx, rec)
		c.g.obs.GenAIEvent("operation_details")
	}
	if c.outcome != "ok" {
		var rec otellog.Record
		nameEvent(&rec, eventException)
		rec.SetSeverity(otellog.SeverityWarn)
		rec.SetSeverityText("WARN")
		rec.SetTimestamp(time.Now())
		rec.AddAttributes(c.genaiAttributes(res)...)
		errType := c.errType
		if errType == "" {
			errType = c.outcome
		}
		msg := c.outcome
		if res.ErrorMessage != "" {
			msg = res.ErrorMessage
		}
		rec.AddAttributes(attribute.String("exception.type", errType), attribute.String("exception.message", msg),
			attribute.String("error.type", errType))
		c.g.o.Telemetry.Events.Emit(c.spanCtx, rec)
		c.g.obs.GenAIEvent("exception")
	}
}

// logsEnabled reports whether log records are exported, which GenAI events need.
func (g *Gateway) logsEnabled() bool {
	return g.o.Telemetry != nil && g.o.Telemetry.Settings != nil && g.o.Telemetry.Settings.LogsEnabled
}

// genaiAttributes are the call's GenAI attributes, for its events.
func (c *call) genaiAttributes(res api.Observation) []attribute.KeyValue {
	out := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", c.labels.Operation),
		attribute.String("gen_ai.provider.name", c.labels.Provider),
		attribute.String("gen_ai.request.model", c.route.Model),
		attribute.String("aigw.client", c.client),
		attribute.String("aigw.backend", c.be.Name),
	}
	if c.route.Alias != "" {
		out = append(out, attribute.String("aigw.alias.name", c.route.Alias))
	}
	out = append(out, c.costAttributes()...)
	if res.ResponseID != "" {
		out = append(out, attribute.String("gen_ai.response.id", res.ResponseID))
	}
	if res.ResponseModel != "" {
		out = append(out, attribute.String("gen_ai.response.model", res.ResponseModel))
	}
	if len(res.FinishReasons) > 0 {
		out = append(out, attribute.StringSlice("gen_ai.response.finish_reasons", res.FinishReasons))
	}
	if u := res.Usage; u != nil {
		out = append(out, attribute.Int64("gen_ai.usage.input_tokens", u.Input), attribute.Int64("gen_ai.usage.output_tokens", u.Output))
	}
	return out
}

// capJSON encodes v as JSON within maxBytes (0 for no cap). Over the cap, it shortens the longest strings in the
// structure first, so the result usually stays valid JSON; only if that isn't enough is the encoding cut.
func capJSON(v any, maxBytes int) (string, bool) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", false
	}
	if maxBytes <= 0 || len(b) <= maxBytes {
		return string(b), false
	}
	generic := toGeneric(v)
	for range 64 {
		if !shortenLongest(generic, len(b)-maxBytes) {
			break
		}
		b, _ = json.Marshal(generic)
		if len(b) <= maxBytes {
			return string(b), true
		}
	}
	return string(b[:maxBytes]), true
}

// capStructured converts v into an attribute value in structured form, within maxBytes of JSON, and reports its size.
func capStructured(v any, maxBytes int) (attribute.Value, int, bool) {
	s, cut := capJSON(v, maxBytes)
	var generic any
	if err := json.Unmarshal([]byte(s), &generic); err != nil {
		// Cut mid-structure: keep it as a string rather than lose it.
		return attribute.StringValue(s), len(s), cut
	}
	return toValue(generic), len(s), cut
}

// toGeneric turns a JSON-able value into maps, slices and scalars.
func toGeneric(v any) any {
	b, _ := json.Marshal(v)
	var g any
	_ = json.Unmarshal(b, &g)
	return g
}

// shortenLongest halves the longest string in a generic structure, by at least the excess when it can, and reports
// whether it found one worth shortening.
func shortenLongest(v any, excess int) bool {
	var longest *string
	var set func(string)
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			for k, val := range t {
				if s, ok := val.(string); ok {
					if longest == nil || len(s) > len(*longest) {
						s := s
						longest = &s
						key, m := k, t
						set = func(n string) { m[key] = n }
					}
					continue
				}
				walk(val)
			}
		case []any:
			for i, val := range t {
				if s, ok := val.(string); ok {
					if longest == nil || len(s) > len(*longest) {
						s := s
						longest = &s
						idx, sl := i, t
						set = func(n string) { sl[idx] = n }
					}
					continue
				}
				walk(val)
			}
		}
	}
	walk(v)
	if longest == nil || len(*longest) <= 64 {
		return false
	}
	keep := max(len(*longest)/2, len(*longest)-excess-16)
	keep = max(keep, 32)
	if keep >= len(*longest) {
		return false
	}
	set((*longest)[:keep] + "…")
	return true
}

// toValue converts a generic JSON value into an attribute value, maps and slices kept structured.
func toValue(v any) attribute.Value {
	switch t := v.(type) {
	case nil:
		return attribute.StringValue("")
	case string:
		return attribute.StringValue(t)
	case bool:
		return attribute.BoolValue(t)
	case float64:
		if t == float64(int64(t)) {
			return attribute.Int64Value(int64(t))
		}
		return attribute.Float64Value(t)
	case []any:
		vals := make([]attribute.Value, len(t))
		for i, x := range t {
			vals[i] = toValue(x)
		}
		return attribute.SliceValue(vals...)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		kvs := make([]attribute.KeyValue, 0, len(keys))
		for _, k := range keys {
			kvs = append(kvs, attribute.KeyValue{Key: attribute.Key(k), Value: toValue(t[k])})
		}
		return attribute.MapValue(kvs...)
	}
	b, _ := json.Marshal(v)
	return attribute.StringValue(string(b))
}
