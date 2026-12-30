package spend

import (
	"time"

	"github.com/Scrin/aigw/internal/config"
)

// calendar tells days, weeks and months apart in limits.time_zone. A date is a time.Time at midnight UTC, whatever the
// zone, so arithmetic on dates never meets a daylight-saving change; only begins turns one into an instant.
type calendar struct{ loc *time.Location }

// dayKey is a date as the ledger and the store name it. As text, days sort by date.
func dayKey(date time.Time) string { return date.Format(time.DateOnly) }

// date is the date at an instant.
func (c calendar) date(at time.Time) time.Time {
	y, m, d := at.In(c.loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// begins is the first instant of a date. Most days begin at midnight; one whose midnight a daylight-saving change
// skips begins when the clocks have jumped, and one whose midnight comes twice begins at the first.
func (c calendar) begins(date time.Time) time.Time {
	const step = 15 * time.Minute // every zone's changes are at whole quarters of an hour
	y, m, d := date.Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, c.loc)
	for c.date(t).Before(date) {
		t = t.Add(step)
	}
	for !c.date(t.Add(-step)).Before(date) {
		t = t.Add(-step)
	}
	return t
}

// period is one day, week or month: its first date, and the first date of the next one.
type period struct{ first, next time.Time }

// periodOf is the window's period a date is in.
func periodOf(window string, date time.Time) period {
	switch window {
	case config.WindowWeekly:
		monday := date.AddDate(0, 0, -(int(date.Weekday())+6)%7)
		return period{monday, monday.AddDate(0, 0, 7)}
	case config.WindowMonthly:
		first := date.AddDate(0, 0, 1-date.Day())
		return period{first, first.AddDate(0, 1, 0)}
	default:
		return period{date, date.AddDate(0, 0, 1)}
	}
}

// oldest is the first date any window can still count on a date: the month's first, or the Monday before it when the
// week began in the month before.
func oldest(date time.Time) time.Time {
	week, month := periodOf(config.WindowWeekly, date).first, periodOf(config.WindowMonthly, date).first
	if week.Before(month) {
		return week
	}
	return month
}
