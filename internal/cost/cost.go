// Package cost decides what an inference call cost: from the price the operator configured for the backend's model,
// else from the cost the backend reported itself. It's API-neutral: modules report usage and a backend's own cost,
// and present the decision in their API.
package cost

import (
	"math"
	"strconv"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

// How a call's cost was decided, as aigw_cost_decisions_total labels it.
const (
	DecisionLocal             = "local"
	DecisionLocalOverProvider = "local_over_provider"
	DecisionProvider          = "provider"
	DecisionNoPrice           = "no_price"
	DecisionNoUsage           = "no_usage"
	DecisionBadProviderCost   = "bad_provider_cost"
	DecisionCallFailed        = "call_failed"
)

// Where a known cost came from, as aigw.cost.source and the source label name it.
const (
	SourceLocal    = "local"
	SourceProvider = "provider"
)

// tokensPerPrice is the unit prices are given in: per million tokens.
const tokensPerPrice = 1_000_000

// significantDigits bounds a computed cost: far more precision than any price has, and few enough digits that sums
// of floats read 0.0000049 rather than 0.0000049000000000000005, the same on every signal.
const significantDigits = 12

func round(v float64) float64 {
	r, err := strconv.ParseFloat(strconv.FormatFloat(v, 'g', significantDigits, 64), 64)
	if err != nil {
		return v
	}
	return r
}

// Breakdown is a computed cost by token class. The classes are disjoint, each token priced once.
type Breakdown struct {
	Input, CacheRead, CacheWrite, Output, Reasoning, Request float64
	// Clamped is set when the counts didn't add up (more cached than input tokens, or more reasoning than output
	// tokens), so a class came out negative and was priced at 0.
	Clamped bool
}

// Total is the call's cost.
func (b Breakdown) Total() float64 {
	return round(b.Input + b.CacheRead + b.CacheWrite + b.Output + b.Reasoning + b.Request)
}

// Compute prices a call's usage. Usage follows the GenAI conventions: input includes cached tokens, read and written,
// and output includes reasoning tokens.
func Compute(u observe.Usage, p config.PriceValues) Breakdown {
	var b Breakdown
	plain := u.Input - u.CacheRead - u.CacheWrite
	if plain < 0 {
		plain, b.Clamped = 0, true
	}
	answer := u.Output - u.Reasoning
	if answer < 0 {
		answer, b.Clamped = 0, true
	}
	per := func(tokens int64, price float64) float64 { return round(float64(tokens) * price / tokensPerPrice) }
	b.Input = per(plain, p.Input)
	b.CacheRead = per(u.CacheRead, p.CacheRead)
	b.CacheWrite = per(u.CacheWrite, p.CacheWrite)
	b.Output = per(answer, p.Output)
	b.Reasoning = per(u.Reasoning, p.Reasoning)
	b.Request = p.Request
	return b
}

// Decision is what a call cost, or why that isn't known.
type Decision struct {
	// Decision is how it was decided: one of the Decision constants.
	Decision string
	// Known is set when the cost is known: Amount in Currency, from Source.
	Known    bool
	Amount   float64
	Currency string
	Source   string
	// Breakdown is set for a cost computed from a configured price.
	Breakdown *Breakdown
	// Upstream is the provider's part of a BYOK cost the backend reported.
	Upstream *float64
	// Missing is why the cost isn't known: no_price, no_usage, bad_provider_cost or call_failed.
	Missing string
}

// Decide decides a call's cost from its usage (nil when the backend reported none), the configured price for its
// model (nil when none applies), the cost the backend reported (nil when none), the backend's currency, and whether
// the call failed or was cancelled.
//
// A configured price wins whenever one applies; without usage it can't be applied, and the cost is unknown rather
// than guessed. Otherwise the backend's own cost is used, with a BYOK call's upstream charge added: what the call cost
// in total.
//
// A failed call that ended before the backend reported what its cost needs is call_failed, whether or not a price
// applies: no_usage and no_price are left to calls that succeeded, where they mean a backend that doesn't report usage
// and a model without a price. A failed call whose cost is known costs what any other does.
func Decide(u *observe.Usage, price *config.PriceValues, provider *api.ProviderCost, currency string, failed bool) Decision {
	d := Decision{Currency: currency}
	switch {
	case failed && u == nil && (price != nil || provider == nil):
		d.Decision, d.Missing = DecisionCallFailed, DecisionCallFailed
	case price != nil && u == nil:
		d.Decision, d.Missing = DecisionNoUsage, DecisionNoUsage
	case price != nil:
		b := Compute(*u, *price)
		d.Decision, d.Known, d.Amount, d.Source, d.Breakdown = DecisionLocal, true, b.Total(), SourceLocal, &b
		if provider != nil {
			d.Decision = DecisionLocalOverProvider
		}
	case provider == nil:
		d.Decision, d.Missing = DecisionNoPrice, DecisionNoPrice
	case !provider.Valid:
		d.Decision, d.Missing = DecisionBadProviderCost, DecisionBadProviderCost
	default:
		d.Decision, d.Known, d.Amount, d.Source = DecisionProvider, true, provider.Amount, SourceProvider
		if provider.BYOK && provider.Upstream != nil && valid(*provider.Upstream) {
			up := *provider.Upstream
			d.Amount = round(d.Amount + up)
			d.Upstream = &up
		}
	}
	return d
}

// valid reports whether a reported amount is a cost: a finite number of at least 0.
func valid(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 }

// ForClient is what the presenter writes into the client's usage objects.
func (d Decision) ForClient() *api.Cost {
	if !d.Known {
		return &api.Cost{Unknown: true}
	}
	return &api.Cost{Amount: d.Amount, Currency: d.Currency, Local: d.Source == SourceLocal}
}
