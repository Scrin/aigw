package webapi

import (
	"encoding/json"
	"strings"
	"testing"
)

const limitsConfig = adminConfig + `limits: { time_zone: Europe/Paris }
costs: { currency: EUR }
`

func TestClientLimits(t *testing.T) {
	f := newAdminFixtureFrom(t, limitsConfig)
	code, body, _ := f.as("ada", "POST", "/api/clients", `{"name":"ci","limits":{"spending":{"daily":{"EUR":1,"USD":1.2},"monthly":{"EUR":20,"USD":24}}},"token":{"token":"aigw_ci"}}`)
	if code != 201 || !strings.Contains(body, `"limits":{"spending":{"daily":{"EUR":1,"USD":1.2},"monthly":{"EUR":20,"USD":24}}}`) {
		t.Fatalf("create: %d %s", code, body)
	}
	// Left out keeps it; null takes it away.
	code, body, _ = f.as("ada", "PATCH", "/api/clients/ci", `{"revision":1,"description":"x"}`)
	if code != 200 || !strings.Contains(body, `"limits":{"spending"`) {
		t.Errorf("an update of another field: %d %s", code, body)
	}
	code, body, _ = f.as("ada", "PATCH", "/api/clients/ci", `{"revision":2,"limits":{"spending":{"weekly":{"EUR":5}}}}`)
	if code != 200 || !strings.Contains(body, `"limits":{"spending":{"weekly":{"EUR":5}}}`) {
		t.Errorf("another limit: %d %s", code, body)
	}
	const shape = `limits: {\"spending\": {\"daily\": {\"EUR\": 1}}} with`
	for in, want := range map[string]string{
		`{}`:                                 "limits.spending: has no entries",
		`{"spending":null}`:                  "limits.spending: has no entries",
		`{"spending":{"daily":null}}`:        "limits.spending: has no entries",
		`{"spending":{"daily":{}}}`:          "limits.spending.daily: has no entries",
		`{"spending":{"daily":{"EUR":0}}}`:   "limits.spending.daily.EUR: must be more than 0",
		`{"spending":{"daily":{"EUR":"1"}}}`: shape,
		`{"spending":{"yearly":{"EUR":1}}}`:  shape,
		`{"tokens":5}`:                       shape,
		`[]`:                                 shape,
		`5`:                                  shape,
	} {
		code, body, _ := f.as("ada", "PATCH", "/api/clients/ci", `{"revision":3,"limits":`+in+`}`)
		if code != 400 || !strings.Contains(body, want) {
			t.Errorf("%s: %d %s, want %s", in, code, body, want)
		}
	}
	// A viewer sees the limit, and may not change it.
	if code, body, _ := f.as("vera", "GET", "/api/clients", ""); code != 200 || !strings.Contains(body, `"weekly":{"EUR":5}`) {
		t.Errorf("a viewer's list: %d %s", code, body)
	}
	if code, _, _ := f.as("vera", "PATCH", "/api/clients/ci", `{"revision":3,"limits":null}`); code != 403 {
		t.Errorf("a viewer lifts a limit: %d", code)
	}
	code, body, _ = f.as("ada", "PATCH", "/api/clients/ci", `{"revision":3,"limits":null}`)
	if code != 200 || strings.Contains(body, `"limits"`) {
		t.Errorf("taking the limit away: %d %s", code, body)
	}
	// The audit says who changed it, from what, to what.
	_, body, _ = f.as("ada", "GET", "/api/audit?limit=1", "")
	if !strings.Contains(body, `"limits":{"old":{"spending":{"weekly":{"EUR":5}}},"new":null}`) || !strings.Contains(body, `"user":"ada"`) {
		t.Errorf("the audit: %s", body)
	}
}

// TestLimitCurrencies: the form learns which currencies to give amounts in, and when a day ends.
func TestLimitCurrencies(t *testing.T) {
	list := func(yaml string) (out struct {
		Currencies map[string][]string `json:"currencies"`
		TimeZone   string              `json:"time_zone"`
	},
	) {
		_, body, _ := newAdminFixtureFrom(t, yaml).as("ada", "GET", "/api/clients", "")
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	two := strings.Replace(limitsConfig, `backends: [`, `backends: [{ name: us, apis: { openai: { base_url: "http://us.example.com/v1" } }, costs: { currency: USD } }, `, 1)
	if l := list(two); len(l.Currencies) != 2 || l.Currencies["EUR"][0] != "b" || l.Currencies["USD"][0] != "us" || l.TimeZone != "Europe/Paris" {
		t.Errorf("%+v", l)
	}
	off := strings.Replace(limitsConfig, "costs: { currency: EUR }", "costs: { enabled: false }", 1)
	if l := list(off); l.Currencies != nil || l.TimeZone != "" {
		t.Errorf("without cost tracking there's no limit to set: %+v", l)
	}
}
