package clients

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/memory"
)

func spending(l config.SpendingLimits) Input {
	return Input{Set: []string{"limits"}, Limits: &config.ClientLimits{Spending: &l}}
}

// lastDetail is the audit's newest entry's detail.
func (f *fixture) lastDetail() string {
	f.t.Helper()
	got, err := f.dir.Audit(context.Background(), store.AuditQuery{Limit: 1})
	if err != nil || len(got) != 1 {
		f.t.Fatalf("the audit: %+v %v", got, err)
	}
	return got[0].Detail
}

func TestLimits(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	inForce := func() *config.SpendingLimits { cs, _ := f.dir.Set().Settings("agent"); return cs.Spending }

	in := spending(config.SpendingLimits{Daily: config.Amounts{"EUR": 10, "USD": 12}})
	if _, err := f.dir.Create(ctx, admin, "agent", in, &TokenInput{Token: "aigw_agent"}, nil); err != nil {
		t.Fatal(err)
	}
	if l := inForce(); l == nil || l.Daily["EUR"] != 10 || l.Daily["USD"] != 12 {
		t.Fatalf("the limit isn't in force: %+v", l)
	}
	if d := f.lastDetail(); !strings.Contains(d, `"limits":{"old":null,"new":{"spending":{"daily":{"EUR":10,"USD":12}}}}`) {
		t.Errorf("the audit of a new client's limit: %s", d)
	}
	// Another field's change keeps the limit, and so does the same limit sent again; neither is a change of it.
	if _, err := f.dir.Update(ctx, admin, "agent", 1, Input{Set: []string{"description"}, Description: "x"}); err != nil || inForce() == nil {
		t.Fatalf("an update of another field: %+v %v", inForce(), err)
	}
	if _, err := f.dir.Update(ctx, admin, "agent", 2, in); err != nil || inForce() == nil {
		t.Fatalf("the same limit again: %+v %v", inForce(), err)
	}
	if d := f.lastDetail(); d != `{"fields":["limits"]}` {
		t.Errorf("the audit of the same limit: %s", d)
	}
	// Who raised it, from what, to what.
	if _, err := f.dir.Update(ctx, admin, "agent", 3, spending(config.SpendingLimits{Daily: config.Amounts{"EUR": 1000}})); err != nil {
		t.Fatal(err)
	}
	if d := f.lastDetail(); !strings.Contains(d, `"limits":{"old":{"spending":{"daily":{"EUR":10,"USD":12}}},"new":{"spending":{"daily":{"EUR":1000}}}}`) {
		t.Errorf("the audit of a raised limit: %s", d)
	}
	if _, err := f.dir.Update(ctx, admin, "agent", 4, Input{Set: []string{"limits"}}); err != nil || inForce() != nil {
		t.Fatalf("taking the limit away: %+v %v", inForce(), err)
	}
	if d := f.lastDetail(); !strings.Contains(d, `"new":null`) {
		t.Errorf("the audit of a limit taken away: %s", d)
	}
}

func TestLimitRefusals(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	for _, tc := range []struct {
		in   Input
		want string
	}{
		{Input{Set: []string{"limits"}, Limits: &config.ClientLimits{}}, "limits.spending: has no entries, which would mean no limit"},
		{spending(config.SpendingLimits{}), "limits.spending: has no entries, which would mean no limit"},
		{spending(config.SpendingLimits{Daily: config.Amounts{}}), "limits.spending.daily: has no entries, which would mean no limit"},
		{spending(config.SpendingLimits{Daily: config.Amounts{"EUR": 0}}), "limits.spending.daily.EUR: must be more than 0"},
		{spending(config.SpendingLimits{Monthly: config.Amounts{"euro": 1}}), "limits.spending.monthly"},
	} {
		_, err := f.dir.Create(ctx, admin, "agent", tc.in, &TokenInput{Token: "aigw_agent"}, nil)
		if kind(err) != KindInvalid || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v, want %q", tc.in.Limits, err, tc.want)
		}
	}
}

// TestLimitWithCostsOff: turning cost tracking off never lifts a limit quietly: its client is held back.
func TestLimitWithCostsOff(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	f := newFixture(t, parse(t, fileConfig), mem)
	if _, err := f.dir.Create(ctx, admin, "agent", spending(config.SpendingLimits{Daily: config.Amounts{"EUR": 1}}), &TokenInput{Token: "aigw_agent"}, nil); err != nil {
		t.Fatal(err)
	}
	_ = f.st.Close()
	g := newFixture(t, parse(t, fileConfig+"costs: { enabled: false }\n"), mem)
	if e := g.dir.entry("agent"); e.HeldBack != HeldInvalid || !strings.Contains(e.Why, "limits.spending: needs cost tracking") {
		t.Errorf("with costs off: %+v", e)
	}
	if _, ok := g.dir.Set().Settings("agent"); ok {
		t.Error("a held-back client is in force")
	}
}

func TestExportLimits(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	want := config.SpendingLimits{Daily: config.Amounts{"EUR": 1, "USD": 1.2}, Monthly: config.Amounts{"EUR": 0.0000001}}
	_, _ = f.dir.Create(ctx, admin, "agent", spending(want), &TokenInput{Token: "aigw_agent"}, nil)
	y, err := f.dir.Export(ctx, admin, "agent")
	if err != nil {
		t.Fatal(err)
	}
	cfg := parse(t, "clients:\n"+indent(y)+fileConfigWithoutClients)
	if l := cfg.Clients[0].Limits; l == nil || !l.Spending.Equal(&want) {
		b, _ := json.Marshal(l)
		t.Errorf("the export didn't parse back: %s\n%s", b, y)
	}
	_, _ = f.dir.Create(ctx, admin, "plain", Input{}, &TokenInput{Token: "aigw_plain"}, nil)
	if y, _ := f.dir.Export(ctx, admin, "plain"); strings.Contains(y, "limits") {
		t.Errorf("a client without a limit exports one:\n%s", y)
	}
}
