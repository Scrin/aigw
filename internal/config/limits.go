package config

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Limits is what every client's limits share.
type Limits struct {
	// TimeZone is when days, weeks and months begin: an IANA name.
	TimeZone string `yaml:"time_zone"`
}

// ClientLimits is what bounds one client's use.
type ClientLimits struct {
	Spending *SpendingLimits `yaml:"spending" json:"spending,omitempty"`
}

// SpendingLimits is how much a client may spend per day, week and month: any combination, each counted on its own. A
// call is refused when any of them is used up.
type SpendingLimits struct {
	Daily   Amounts `yaml:"daily,omitempty" json:"daily,omitempty"`
	Weekly  Amounts `yaml:"weekly,omitempty" json:"weekly,omitempty"`
	Monthly Amounts `yaml:"monthly,omitempty" json:"monthly,omitempty"`
}

// Amounts are amounts of money by currency. As a limit, each is all of the same allowance: with 1 EUR and 1.20 USD,
// 0.50 EUR spent is half of it, and leaves 0.50 EUR or 0.60 USD.
type Amounts map[string]float64

// The windows a spending limit may be set for. Days begin at midnight, weeks on Monday and months on the 1st, in
// limits.time_zone.
const (
	WindowDaily   = "daily"
	WindowWeekly  = "weekly"
	WindowMonthly = "monthly"
)

// SpendingWindow is one window's limit.
type SpendingWindow struct {
	Window string
	Limit  Amounts
}

// Windows are the windows a limit is set for, the shortest first.
func (l *SpendingLimits) Windows() []SpendingWindow {
	if l == nil {
		return nil
	}
	out := make([]SpendingWindow, 0, 3)
	for _, w := range []SpendingWindow{{WindowDaily, l.Daily}, {WindowWeekly, l.Weekly}, {WindowMonthly, l.Monthly}} {
		if w.Limit != nil {
			out = append(out, w)
		}
	}
	return out
}

// Unlisted are the windows whose limit has no amount in a currency. Spending in it can't be counted against them, so
// a call that costs something in it is refused.
func (l *SpendingLimits) Unlisted(currency string) []string {
	var out []string
	for _, w := range l.Windows() {
		if _, ok := w.Limit[currency]; !ok {
			out = append(out, w.Window)
		}
	}
	return out
}

// Clone is a copy that shares nothing with l.
func (l *SpendingLimits) Clone() *SpendingLimits {
	if l == nil {
		return nil
	}
	return &SpendingLimits{Daily: maps.Clone(l.Daily), Weekly: maps.Clone(l.Weekly), Monthly: maps.Clone(l.Monthly)}
}

// Equal reports whether two limits are the same; nil is no limit.
func (l *SpendingLimits) Equal(o *SpendingLimits) bool {
	if l == nil || o == nil {
		return l == o
	}
	return maps.Equal(l.Daily, o.Daily) && maps.Equal(l.Weekly, o.Weekly) && maps.Equal(l.Monthly, o.Monthly)
}

// Used is the part of the limit that's spent, 1 being all of it: each currency's spending as a part of its amount,
// added up. Spending in a currency the limit has no amount in doesn't count. It's the one definition of a limit's use:
// the gateway refuses by it, and the metrics and the web UI show it.
func (a Amounts) Used(spent map[string]float64) float64 {
	used := 0.0
	for _, currency := range slices.Sorted(maps.Keys(a)) { // in one order, so the same spending is always the same use
		used += spent[currency] / a[currency]
	}
	return RoundAmount(used)
}

// String writes the amounts as the config file would, currencies in order.
func (a Amounts) String() string {
	parts := make([]string, 0, len(a))
	for _, currency := range slices.Sorted(maps.Keys(a)) {
		parts = append(parts, currency+": "+strconv.FormatFloat(a[currency], 'f', -1, 64))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

// significantDigits bounds a computed amount: far more precision than any price has, and few enough digits that sums
// of floats read 0.0000049 rather than 0.0000049000000000000005, the same on every signal, and that ten calls of 0.1
// use up a limit of 1.
const significantDigits = 12

// RoundAmount rounds a computed cost, or a part of a limit, to the digits that mean something. It's always finite: one
// past what a float holds is the largest there is, as JSON has no infinity.
func RoundAmount(v float64) float64 {
	r, err := strconv.ParseFloat(strconv.FormatFloat(v, 'g', significantDigits, 64), 64)
	if err != nil {
		r = v
	}
	return min(r, math.MaxFloat64)
}

// Location is limits.time_zone, which validation has checked.
func (l Limits) Location() *time.Location {
	loc, err := time.LoadLocation(l.TimeZone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// LimitsSpending reports whether any of the file's clients has a spending limit.
func (c *Config) LimitsSpending() bool {
	return slices.ContainsFunc(c.Clients, func(cl Client) bool { return cl.Limits != nil && cl.Limits.Spending != nil })
}

// KeepsSpending reports whether what clients spend is kept across restarts: with a store, unless
// store.spending.enabled turns it off.
func (c *Config) KeepsSpending() bool {
	return c.Store.Driver != "" && (c.Store.Spending.Enabled == nil || *c.Store.Spending.Enabled)
}

// CountsSpending reports whether what clients spend is counted: when it's kept, or when a client could have a limit,
// in the file or made in the web UI.
func (c *Config) CountsSpending() bool {
	return c.KeepsSpending() || c.LimitsSpending() || c.Store.Clients.Enabled
}

// Free reports whether a price is 0 throughout, so a call at it costs nothing whatever it uses.
func (p Price) Free() bool { return p.Values() == PriceValues{} }

func (c *Config) validateLimits(e *errs) {
	switch _, err := time.LoadLocation(c.Limits.TimeZone); {
	case c.Limits.TimeZone == "" || c.Limits.TimeZone == "Local":
		e.add("limits.time_zone", "must be an IANA name, e.g. UTC or Europe/Paris")
	case err != nil:
		e.add("limits.time_zone", "%q isn't a time zone this system knows: use an IANA name, e.g. UTC or Europe/Paris", c.Limits.TimeZone)
	}
}

// clientLimits checks one client's limits, their keys prefixed. A block or a window with nothing in it is refused: it
// would mean no limit at all.
func (c *Config) clientLimits(e *errs, prefix string, l *ClientLimits) {
	if l == nil {
		return
	}
	if l.Spending == nil {
		e.add(prefix+"limits", "has no entries, which would mean no limit: set limits.spending, or remove the key")
		return
	}
	prefix += "limits.spending"
	windows := l.Spending.Windows()
	if len(windows) == 0 {
		e.add(prefix, "has no entries, which would mean no limit: set daily, weekly or monthly, or remove the key")
		return
	}
	if !c.Costs.Enabled {
		e.add(prefix, "needs cost tracking, to know what the client spends: set costs.enabled: true, or remove the limit")
	}
	for _, w := range windows {
		key := prefix + "." + w.Window
		if len(w.Limit) == 0 {
			e.add(key, "has no entries, which would mean no limit: list amounts by currency, e.g. { EUR: 1 }, or remove the key")
		}
		for _, currency := range slices.Sorted(maps.Keys(w.Limit)) {
			validateCurrency(e, key, currency, true)
			switch v := w.Limit[currency]; {
			case math.IsNaN(v) || math.IsInf(v, 0):
				e.add(key+"."+currency, "isn't a finite number")
			case v <= 0:
				e.add(key+"."+currency, "must be more than 0: to stop a client spending at all, take away its backends or remove it")
			}
		}
	}
}

// spendingReport is what the settings report works out about a client's spending limits: the backends it may use that
// refuse its calls, as a window doesn't list their currency, and those with no price for some models, whose calls count
// only when the backend reports a cost itself.
func (c *Config) spendingReport(cl *Client) (refused, unpriced string) {
	access := c.ClientSettings(cl).Access()
	var off, bare []string
	for i := range c.Backends {
		b := &c.Backends[i]
		if !access.AllowsBackend(b.Name) {
			continue
		}
		s := c.Settings(b)
		if windows := cl.Limits.Spending.Unlisted(s.Currency); len(windows) > 0 {
			off = append(off, fmt.Sprintf("%s (no %s in %s)", b.Name, s.Currency, strings.Join(windows, ", ")))
			continue
		}
		if len(s.Prices) == 0 {
			bare = append(bare, b.Name)
		}
	}
	or := func(l []string, note string) string {
		if len(l) == 0 {
			return "(none)"
		}
		return strings.Join(l, ", ") + ": " + note
	}
	return or(off, "calls are refused, except for models priced at 0"),
		or(bare, "no prices, so a call counts only when the backend reports its cost")
}
