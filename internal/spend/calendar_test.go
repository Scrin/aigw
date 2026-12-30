package spend

import (
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/config"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func instant(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// TestPeriods: when the day, week and month an instant is in began, and when the next ones do.
func TestPeriods(t *testing.T) {
	for _, tc := range []struct {
		name, zone, at, window, began, resets string
	}{
		{"a day", "UTC", "2026-12-30T14:00:00Z", config.WindowDaily, "2026-12-30T00:00:00Z", "2026-12-31T00:00:00Z"},
		{"a week from Monday", "UTC", "2026-12-30T14:00:00Z", config.WindowWeekly, "2026-12-28T00:00:00Z", "2027-01-04T00:00:00Z"},
		{"a week on its Sunday", "UTC", "2026-12-27T23:59:59Z", config.WindowWeekly, "2026-12-21T00:00:00Z", "2026-12-28T00:00:00Z"},
		{"a week on its Monday", "UTC", "2026-12-28T00:00:00Z", config.WindowWeekly, "2026-12-28T00:00:00Z", "2027-01-04T00:00:00Z"},
		{"a month at the year's end", "UTC", "2026-12-31T23:59:59Z", config.WindowMonthly, "2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z"},
		{"a month from its last day", "UTC", "2027-01-31T12:00:00Z", config.WindowMonthly, "2027-01-01T00:00:00Z", "2027-02-01T00:00:00Z"},
		{"a leap February", "UTC", "2028-02-29T12:00:00Z", config.WindowMonthly, "2028-02-01T00:00:00Z", "2028-03-01T00:00:00Z"},
		{"a zone ahead of UTC", "Europe/Paris", "2026-12-31T23:30:00Z", config.WindowDaily, "2027-01-01T00:00:00+01:00", "2027-01-02T00:00:00+01:00"},
		{"a zone behind UTC", "America/New_York", "2026-12-31T23:30:00Z", config.WindowDaily, "2026-12-31T00:00:00-05:00", "2027-01-01T00:00:00-05:00"},
		// Clocks jump from 02:00 to 03:00 on 29 March 2026, a day of 23 hours, and back on 25 October, one of 25.
		{"the day clocks go forward", "Europe/Paris", "2026-03-29T12:00:00+02:00", config.WindowDaily, "2026-03-29T00:00:00+01:00", "2026-03-30T00:00:00+02:00"},
		{"the week clocks go forward", "Europe/Paris", "2026-03-29T12:00:00+02:00", config.WindowWeekly, "2026-03-23T00:00:00+01:00", "2026-03-30T00:00:00+02:00"},
		{"the day clocks go back", "Europe/Paris", "2026-10-25T12:00:00+01:00", config.WindowDaily, "2026-10-25T00:00:00+02:00", "2026-10-26T00:00:00+01:00"},
		{"the month clocks go back", "Europe/Paris", "2026-10-25T12:00:00+01:00", config.WindowMonthly, "2026-10-01T00:00:00+02:00", "2026-11-01T00:00:00+01:00"},
		// Cuba changed its clocks at midnight in 2024: 10 March began at 01:00, and 3 November had midnight twice.
		{"a day without a midnight", "America/Havana", "2024-03-10T12:00:00-04:00", config.WindowDaily, "2024-03-10T01:00:00-04:00", "2024-03-11T00:00:00-04:00"},
		{"a day with two midnights", "America/Havana", "2024-11-03T12:00:00-05:00", config.WindowDaily, "2024-11-03T00:00:00-04:00", "2024-11-04T00:00:00-05:00"},
	} {
		c := calendar{zone(t, tc.zone)}
		p := periodOf(tc.window, c.date(instant(t, tc.at)))
		if began := c.begins(p.first); !began.Equal(instant(t, tc.began)) {
			t.Errorf("%s: began %s, want %s", tc.name, began.Format(time.RFC3339), tc.began)
		}
		if resets := c.begins(p.next); !resets.Equal(instant(t, tc.resets)) {
			t.Errorf("%s: resets %s, want %s", tc.name, resets.Format(time.RFC3339), tc.resets)
		}
	}
}

// TestBeginsIsTheFirstInstant: over years of days in zones with every kind of change, a day begins at an instant that's
// on it, with the instant before on the day before.
func TestBeginsIsTheFirstInstant(t *testing.T) {
	for _, name := range []string{"UTC", "Europe/Paris", "America/New_York", "America/Havana", "Asia/Beirut", "Australia/Lord_Howe", "Asia/Kathmandu", "Africa/Cairo"} {
		c := calendar{zone(t, name)}
		for d := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC); d.Year() < 2028; d = d.AddDate(0, 0, 1) {
			at := c.begins(d)
			if !c.date(at).Equal(d) || !c.date(at.Add(-time.Second)).Equal(d.AddDate(0, 0, -1)) {
				t.Errorf("%s: %s begins at %s", name, dayKey(d), at.Format(time.RFC3339))
			}
		}
	}
}

func TestOldest(t *testing.T) {
	for day, want := range map[string]string{
		"2026-12-30": "2026-12-01", // the week began within the month
		"2026-10-02": "2026-09-28", // the week began before the month did
		"2027-01-01": "2026-12-28",
		"2026-06-01": "2026-06-01", // a Monday, the 1st
	} {
		d, _ := time.Parse(time.DateOnly, day)
		if got := dayKey(oldest(d)); got != want {
			t.Errorf("on %s the oldest day that counts is %s, want %s", day, got, want)
		}
	}
}
