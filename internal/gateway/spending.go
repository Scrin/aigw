package gateway

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/config"
)

// Spending counts what clients spend and says when a limit is used up. It answers from memory: the gateway never
// waits for a store.
type Spending interface {
	// Exhausted is the window of a client's limits that's used up, and when it begins again; "" when none is.
	Exhausted(ctx context.Context, client string, limits *config.SpendingLimits) (window string, resets time.Time)
	// Charge adds a call's cost to what its client spent.
	Charge(ctx context.Context, client, currency string, amount float64)
	// Uncounted records a call whose cost isn't known, for one of observe.UncountedReasons.
	Uncounted(ctx context.Context, client, currency, reason string)
}

// The refusals of a client's spending limit.
const (
	// reasonSpendingLimit is a limit used up; reasonSpendingCurrency a backend that bills in a currency the limit has no
	// amount in, so what the call costs couldn't be counted against it.
	reasonSpendingLimit    = "spending_limit"
	reasonSpendingCurrency = "spending_currency"
)

// free reports whether the model's configured price is 0 throughout: whatever the call uses, it costs nothing.
func (c *call) free() bool {
	p, ok := c.be.Settings.PriceFor(c.route.Model)
	return ok && p.Free()
}

// maySpend reports whether the client's spending limit lets the call go ahead, refusing it when it doesn't. A call is
// let through until the limit is used up, whatever it may cost itself, and running calls are never cut, so a limit can
// be passed by what's running when it's reached. A model priced at 0 is never refused.
func (c *call) maySpend() bool {
	limits := c.cs.Spending
	if limits == nil || c.g.o.Spending == nil || c.free() {
		return true
	}
	if currency := c.be.Settings.Currency; len(limits.Unlisted(currency)) > 0 {
		c.reject(reasonSpendingCurrency, api.Errorf(api.ErrForbidden, reasonSpendingCurrency, fmt.Sprintf(
			"model %q: this client's spending limit has no amount in %s, the currency its backend bills in", c.req.Model, currency)))
		return false
	}
	window, resets := c.g.o.Spending.Exhausted(c.ctx(), c.client, limits)
	if window == "" {
		return true
	}
	trace.SpanFromContext(c.ctx()).SetAttributes(attribute.String("aigw.spending.window", window))
	// When to come back, in seconds; and for OpenAI's SDKs, which would otherwise try again within seconds, that trying
	// again is no use. The message gives no amounts: costs.responses may be hiding costs from the client.
	wait := max(1, int64(math.Ceil(resets.Sub(c.g.clk.Now()).Seconds())))
	c.w.Header().Set("Retry-After", strconv.FormatInt(wait, 10))
	c.w.Header().Set("X-Should-Retry", "false")
	c.reject(reasonSpendingLimit, api.Errorf(api.ErrQuota, "insufficient_quota", fmt.Sprintf(
		"the %s spending limit is used up; it resets at %s", window, resets.Format(time.RFC3339))), "spending_window", window)
	return false
}

// charge counts the call against what its client spent: its cost, or that the cost isn't known. A call to a model
// priced at 0 cost nothing, however it ended.
func (c *call) charge() {
	s, d := c.g.o.Spending, c.cost
	switch {
	case s == nil || c.free():
	case d.Known:
		s.Charge(c.ctx(), c.client, d.Currency, d.Amount)
	default:
		s.Uncounted(c.ctx(), c.client, d.Currency, d.Missing)
	}
}
