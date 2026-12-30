package config

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Setting is one effective setting and where its value came from.
type Setting struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Source string `json:"source"`
}

// The sources of a setting.
const (
	FromConfig  = "config"
	FromDefault = "default"
	// FromDerived marks what the report works out from other settings.
	FromDerived = "derived"
)

// Effective lists every setting in effect, with defaults filled in and each backend's and client's inherited
// values resolved, marking which ones the file set. Hashes are masked. raw is the file as read.
func Effective(cfg *Config, raw []byte) ([]Setting, error) {
	set := map[string]bool{}
	var root yaml.Node
	if err := yaml.NewDecoder(bytes.NewReader(raw)).Decode(&root); err != nil && err.Error() != "EOF" {
		return nil, err
	}
	if len(root.Content) > 0 {
		collectKeys(root.Content[0], "", set)
	}
	var out []Setting
	add := func(key, value string) {
		src := FromDefault
		if set[key] {
			src = FromConfig
		}
		out = append(out, Setting{Key: key, Value: value, Source: src})
	}
	flatten(reflect.ValueOf(cfg).Elem(), "", func(key string, v reflect.Value) {
		switch key {
		case "clients", "backends", "aliases", "ui.auth.users":
			return
		case "store.spending.enabled":
			if v.IsNil() { // on with a store
				add(key, strconv.FormatBool(cfg.KeepsSpending()))
				return
			}
		}
		add(key, format(key, v))
	})
	if cfg.CountsSpending() {
		counted := "in memory: a restart resets it to zero"
		if cfg.KeepsSpending() {
			counted = "in the store: it survives a restart"
		}
		out = append(out, Setting{Key: "limits.effective.spending_counted", Value: counted, Source: FromDerived})
	}
	if cfg.UI.Auth.None {
		add("ui.auth", "none")
	}
	for i := range cfg.UI.Auth.Users {
		u := &cfg.UI.Auth.Users[i]
		prefix := "ui.auth.users[" + u.Name + "]."
		rawPrefix := fmt.Sprintf("ui.auth.users[%d].", i)
		flatten(reflect.ValueOf(u).Elem(), "", func(key string, v reflect.Value) {
			src := FromDefault
			if set[rawPrefix+key] {
				src = FromConfig
			}
			out = append(out, Setting{Key: prefix + key, Value: format(key, v), Source: src})
		})
		out = append(out, Setting{Key: prefix + "effective.role", Value: u.EffectiveRole(), Source: inherited(u.Role != "", "the default, viewer")})
	}
	for i := range cfg.Clients {
		c := &cfg.Clients[i]
		prefix := "clients[" + c.Name + "]."
		rawPrefix := fmt.Sprintf("clients[%d].", i)
		flatten(reflect.ValueOf(c).Elem(), "", func(key string, v reflect.Value) {
			src := FromDefault
			if set[rawPrefix+key] {
				src = FromConfig
			}
			out = append(out, Setting{Key: prefix + key, Value: format(key, v), Source: src})
		})
		s := cfg.ClientSettings(c)
		out = append(out,
			Setting{Key: prefix + "effective.max_request_body", Value: ByteSize(s.MaxRequestBody).String(), Source: inherited(c.MaxRequestBody != nil, "server.max_request_body")},
			Setting{Key: prefix + "effective.streaming.forward_usage", Value: s.ForwardUsage, Source: inherited(c.Streaming != nil && c.Streaming.ForwardUsage != "", "streaming.forward_usage")},
			Setting{Key: prefix + "effective.costs.responses", Value: strconv.FormatBool(s.SeesCosts), Source: inherited(c.Costs != nil && c.Costs.Responses != nil, "costs.responses")},
		)
		if s.Spending != nil {
			refused, unpriced := cfg.spendingReport(c)
			out = append(out,
				Setting{Key: prefix + "effective.limits.spending.refused_backends", Value: refused, Source: FromDerived},
				Setting{Key: prefix + "effective.limits.spending.unpriced_backends", Value: unpriced, Source: FromDerived},
			)
		}
	}
	for i := range cfg.Backends {
		b := &cfg.Backends[i]
		prefix := "backends[" + b.Name + "]."
		rawPrefix := fmt.Sprintf("backends[%d].", i)
		flatten(reflect.ValueOf(b).Elem(), "", func(key string, v reflect.Value) {
			if v.Kind() == reflect.Pointer && v.IsNil() {
				return // shown below with the value it inherits
			}
			src := FromDefault
			if set[rawPrefix+key] {
				src = FromConfig
			}
			out = append(out, Setting{Key: prefix + key, Value: format(key, v), Source: src})
		})
		s := cfg.Settings(b)
		eff := func(key, value string, own bool, global string) {
			out = append(out, Setting{Key: prefix + "effective." + key, Value: value, Source: inherited(own, global)})
		}
		eff("timeouts.connect", s.ConnectTimeout.String(), b.Timeouts.Connect != nil, "timeouts.connect")
		eff("timeouts.request", s.RequestTimeout.String(), b.Timeouts.Request != nil, "timeouts.request")
		eff("timeouts.stream_idle", s.StreamIdleTimeout.String(), b.Timeouts.StreamIdle != nil, "timeouts.stream_idle")
		eff("retries.max", strconv.Itoa(s.RetryMax), b.Retries.Max != nil, "retries.max")
		eff("retries.initial_backoff", s.RetryInitial.String(), b.Retries.InitialBackoff != nil, "retries.initial_backoff")
		eff("retries.max_backoff", s.RetryMaxWait.String(), b.Retries.MaxBackoff != nil, "retries.max_backoff")
		eff("retries.on_status", fmt.Sprint(s.RetryOnStatus), b.Retries.OnStatus != nil, "retries.on_status")
		eff("discovery.interval", s.DiscoveryInterval.String(), b.Discovery.Interval != nil, "discovery.interval")
		eff("discovery.timeout", s.Timeout.String(), b.Discovery.Timeout != nil, "discovery.timeout")
		eff("inject_stream_usage", strconv.FormatBool(s.InjectStreamUsage), b.InjectStreamUsage != nil, "inject_stream_usage")
		eff("max_response_body", ByteSize(s.MaxResponseBody).String(), b.MaxResponseBody != nil, "max_response_body")
		eff("pool.max_idle_conns", strconv.Itoa(s.MaxIdleConns), b.Pool.MaxIdleConns != nil, "pool.max_idle_conns")
		eff("pool.max_conns", strconv.Itoa(s.MaxConns), b.Pool.MaxConns != nil, "pool.max_conns")
		eff("pool.idle_conn_timeout", s.IdleConnTimeout.String(), b.Pool.IdleConnTimeout != nil, "pool.idle_conn_timeout")
		eff("headers.forward_to_backend", strings.Join(s.ForwardToBackend, ","), len(b.Headers.ForwardToBackend) > 0, "headers.forward_to_backend")
		eff("headers.forward_to_client", strings.Join(s.ToClient, ","), len(b.Headers.ForwardToClient) > 0, "headers.forward_to_client")
		eff("costs.currency", s.Currency, b.Costs != nil && b.Costs.Currency != "", "costs.currency")
		for _, p := range s.Prices {
			out = append(out, Setting{Key: prefix + "effective.costs.prices[" + p.Model + "]", Value: priceLine(s.Currency, p), Source: FromConfig})
		}
	}
	for _, a := range cfg.Aliases {
		prefix := "aliases[" + a.Name + "]."
		out = append(out, Setting{Key: prefix + "target", Value: a.Target, Source: FromConfig})
		bName, _, _ := a.Split()
		listing := "discovered: whether the backend lists it shows at runtime (aigw_alias_target_available)"
		var clients []string
		if b := cfg.backend(bName); b != nil {
			s := cfg.Settings(b)
			switch {
			case s.ForwardUnknown:
				listing = "forwarded: the backend forwards models it doesn't list"
			case !s.DiscoveryEnabled:
				listing = "static: on the backend's model list"
			}
			_, model, _ := a.Split()
			for i := range cfg.Clients {
				if cfg.ClientSettings(&cfg.Clients[i]).Access().Allows(bName, model) {
					clients = append(clients, cfg.Clients[i].Name)
				}
			}
		}
		usable := strings.Join(clients, ", ")
		if usable == "" {
			usable = "(none: no client may use backend " + bName + " or this model on it)"
		}
		price := "(none: no price entry matches; a cost the backend reports is used)"
		if b := cfg.backend(bName); b != nil {
			s := cfg.Settings(b)
			_, model, _ := a.Split()
			if p, ok := s.PriceFor(model); ok {
				price = priceLine(s.Currency, p) + " (prices[" + p.Model + "])"
			}
		}
		out = append(out,
			Setting{Key: prefix + "effective.target_listing", Value: listing, Source: FromDerived},
			Setting{Key: prefix + "effective.clients", Value: usable, Source: FromDerived},
			Setting{Key: prefix + "effective.price", Value: price, Source: FromDerived},
		)
	}
	return out, nil
}

// priceLine writes a price entry with its defaults filled in, per million tokens, and the currency.
func priceLine(currency string, p Price) string {
	v := p.Values()
	f := func(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }
	return fmt.Sprintf("%s per million tokens: input %s, output %s, cache_read %s, cache_write %s, reasoning %s; request %s per call",
		currency, f(v.Input), f(v.Output), f(v.CacheRead), f(v.CacheWrite), f(v.Reasoning), f(v.Request))
}

func inherited(own bool, global string) string {
	if own {
		return FromConfig
	}
	return "inherited from " + global
}

// collectKeys records the dotted keys a YAML document sets, lists by index.
func collectKeys(n *yaml.Node, prefix string, set map[string]bool) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			key := prefix + n.Content[i].Value
			set[key] = true
			collectKeys(n.Content[i+1], key+".", set)
		}
	case yaml.SequenceNode:
		p := strings.TrimSuffix(prefix, ".")
		for i, c := range n.Content {
			collectKeys(c, fmt.Sprintf("%s[%d].", p, i), set)
		}
	}
}

// leafType reports whether a type is shown as one value rather than walked into.
func leafType(t reflect.Type) bool {
	switch t {
	case reflect.TypeFor[Duration](), reflect.TypeFor[ByteSize](), reflect.TypeFor[MetricsAuth]():
		return true
	}
	return false
}

// flatten walks a struct's fields by their YAML names, calling f for each leaf: scalars, lists, maps.
func flatten(v reflect.Value, prefix string, f func(key string, v reflect.Value)) {
	t := v.Type()
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if name == "" || name == "-" || !field.IsExported() {
			continue
		}
		fv := v.Field(i)
		key := prefix + name
		ft := field.Type
		inner := fv
		if ft.Kind() == reflect.Pointer && ft.Elem().Kind() == reflect.Struct && !leafType(ft.Elem()) {
			if fv.IsNil() {
				f(key, fv)
				continue
			}
			inner = fv.Elem()
		}
		if inner.Kind() == reflect.Struct && !leafType(inner.Type()) {
			flatten(inner, key+".", f)
			continue
		}
		f(key, fv)
	}
}

// format writes a value as the config file would, masking hashes.
func format(key string, v reflect.Value) string {
	if key == "models" && v.Kind() == reflect.Pointer && v.IsNil() {
		return "(every model)"
	}
	if key == "limits" && v.Kind() == reflect.Pointer && v.IsNil() {
		return "(no limit)"
	}
	if a, ok := v.Interface().(Amounts); ok {
		if a == nil {
			return "(no limit)"
		}
		return a.String()
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return "(unset)"
		}
		v = v.Elem()
	}
	if strings.HasSuffix(key, "token_hashes") || strings.HasSuffix(key, "password_hash") {
		return mask(v)
	}
	if key == "backends" && v.Kind() == reflect.Slice && v.IsNil() {
		return "(every backend)"
	}
	if strings.HasSuffix(key, "proxy_url") && v.Kind() == reflect.String {
		return RedactURL(v.String())
	}
	if m, ok := v.Interface().(MetricsAuth); ok {
		if m.None {
			return "none"
		}
		var parts []string
		if len(m.BearerTokenHashes) > 0 {
			parts = append(parts, "bearer_token_hashes: "+mask(reflect.ValueOf(m.BearerTokenHashes)))
		}
		if m.Basic != nil {
			parts = append(parts, "basic: { username: "+m.Basic.Username+", password_hash: $argon2id$… }")
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	}
	if v.Kind() == reflect.Map && v.Len() > 0 {
		keys := make([]string, 0, v.Len())
		for _, k := range v.MapKeys() {
			keys = append(keys, fmt.Sprint(k.Interface()))
		}
		slices.Sort(keys)
		return "{" + strings.Join(keys, ", ") + "}"
	}
	b, err := yaml.Marshal(v.Interface())
	if err != nil {
		return fmt.Sprint(v.Interface())
	}
	s := strings.TrimSpace(string(b))
	if strings.Contains(s, "\n") {
		var flow yaml.Node
		if err := flow.Encode(v.Interface()); err == nil {
			flow.Style = yaml.FlowStyle
			for _, c := range flow.Content {
				c.Style = yaml.FlowStyle
			}
			if fb, err := yaml.Marshal(&flow); err == nil {
				return strings.TrimSpace(string(fb))
			}
		}
	}
	return s
}

func mask(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Slice:
		parts := make([]string, v.Len())
		for i := range v.Len() {
			parts[i] = maskOne(v.Index(i).String())
		}
		return "[" + strings.Join(parts, ", ") + "]"
	default:
		return maskOne(v.String())
	}
}

func maskOne(s string) string {
	switch {
	case s == "":
		return ""
	case strings.HasPrefix(s, "sha256:") && len(s) > 15:
		return s[:15] + "…"
	case strings.HasPrefix(s, "$argon2id$"):
		return "$argon2id$…"
	default:
		return "***"
	}
}
