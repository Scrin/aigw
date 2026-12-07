package openai

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/Scrin/aigw/internal/api"
)

// usageCost are the cost fields OpenRouter adds to a usage object, in every API it serves: what it charged, whether
// the call ran on the user's own provider key (BYOK), and for such a call the provider's own charge.
type usageCost struct {
	Cost        json.RawMessage `json:"cost"`
	IsBYOK      *bool           `json:"is_byok"`
	CostDetails *struct {
		UpstreamInferenceCost json.RawMessage `json:"upstream_inference_cost"`
	} `json:"cost_details"`
}

// provider is the cost the backend reported, or nil when it reported none.
func (u *usageCost) provider() *api.ProviderCost {
	if u == nil || isNull(u.Cost) {
		return nil
	}
	pc := &api.ProviderCost{}
	pc.Amount, pc.Valid = amount(u.Cost)
	if u.IsBYOK != nil {
		pc.BYOK = *u.IsBYOK
	}
	if d := u.CostDetails; d != nil {
		if v, ok := amount(d.UpstreamInferenceCost); ok {
			pc.Upstream = &v
		}
	}
	return pc
}

// amount reads a reported cost: a finite number of at least 0.
func amount(raw json.RawMessage) (float64, bool) {
	var v float64
	if isNull(raw) || json.Unmarshal(raw, &v) != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}
	return v, true
}

func isNull(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || bytes.Equal(t, []byte("null"))
}

// costFields are every cost field a usage object can carry, OpenRouter's and aigw's own cost_currency.
var costFields = []string{"cost", "cost_currency", "is_byok", "cost_details"}

// costs is the cost part of a presenter: whether the client sees costs at all, and the cost the core decided.
type costs struct {
	hide bool
	cost *api.Cost
}

func (c *costs) SetCost(x *api.Cost) { c.cost = x }

// active reports whether usage objects need rewriting.
func (c *costs) active() bool { return c.hide || c.cost != nil }

// usage rewrites a usage object's cost fields, reporting whether it changed them:
//   - for a client that doesn't see costs, every cost field goes, the backend's included;
//   - an unknown cost removes a cost the backend sent, which aigw can't stand behind;
//   - a cost aigw computed replaces the backend's: cost, its currency, is_byok false, and no cost_details, so a client
//     that reads cost_details for BYOK shows aigw's figure;
//   - a cost the backend reported stays as it sent it, with the currency added.
func (c *costs) usage(raw json.RawMessage) (json.RawMessage, bool) {
	if !c.active() {
		return raw, false
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return raw, false
	}
	switch {
	case c.hide:
		for _, k := range costFields {
			delete(m, k)
		}
	case c.cost.Unknown:
		delete(m, "cost")
		delete(m, "cost_currency")
	case c.cost.Local:
		m["cost"] = plainNumber(c.cost.Amount)
		m["cost_currency"] = quoted(c.cost.Currency)
		m["is_byok"] = json.RawMessage("false")
		delete(m, "cost_details")
	default:
		m["cost_currency"] = quoted(c.cost.Currency)
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw, false
	}
	return out, true
}

// rewriteObject rewrites a JSON object: the model, where it has one, and its usage object, dropped when dropUsage is
// set, else with its cost fields rewritten. Anything that isn't an object comes back as it was.
func (c *costs) rewriteObject(b []byte, model string, dropUsage bool) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(b, &m) != nil || m == nil {
		return b
	}
	changed := false
	if _, ok := m["model"]; ok && model != "" {
		m["model"] = quoted(model)
		changed = true
	}
	if u, ok := m["usage"]; ok {
		switch {
		case dropUsage:
			delete(m, "usage")
			changed = true
		case !isNull(u):
			if nu, ok := c.usage(u); ok {
				m["usage"] = nu
				changed = true
			}
		}
	}
	if !changed {
		return b
	}
	out, err := json.Marshal(m)
	if err != nil {
		return b
	}
	return out
}

// significantDigits bounds a cost as written for clients: enough for any real price, and few enough that sums of
// floats print as 0.0000043 rather than 0.000004300000000000001.
const significantDigits = 12

// plainNumber writes a cost as a plain decimal, as OpenRouter does: 0.0000125, not 1.25e-05.
func plainNumber(v float64) json.RawMessage {
	r, err := strconv.ParseFloat(strconv.FormatFloat(v, 'g', significantDigits, 64), 64)
	if err != nil {
		r = v
	}
	return json.RawMessage(strconv.FormatFloat(r, 'f', -1, 64))
}

func quoted(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}

// perToken writes a price per million tokens as OpenRouter's model list does: per token, as a decimal string. It
// shifts the decimal point rather than dividing, so 0.15 becomes "0.00000015", not "0.00000014999999999999999".
func perToken(perMillion float64) string {
	s := strconv.FormatFloat(perMillion, 'f', -1, 64)
	whole, frac, _ := strings.Cut(s, ".")
	digits := whole + frac
	point := len(whole) - 6
	if point <= 0 {
		digits = strings.Repeat("0", 1-point) + digits
		point = 1
	}
	whole = strings.TrimLeft(digits[:point], "0")
	if whole == "" {
		whole = "0"
	}
	frac = strings.TrimRight(digits[point:], "0")
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

// pricing renders a listed model's prices as OpenRouter's pricing object, with the currency, which OpenRouter's lacks
// because it's always US dollars there.
func pricing(p *api.Pricing) map[string]any {
	out := map[string]any{
		"prompt": perToken(p.Input), "completion": perToken(p.Output),
		"input_cache_read": perToken(p.CacheRead), "input_cache_write": perToken(p.CacheWrite),
		"internal_reasoning": perToken(p.Reasoning), "currency": p.Currency,
	}
	if p.Request > 0 {
		out["request"] = strconv.FormatFloat(p.Request, 'f', -1, 64)
	}
	return out
}
