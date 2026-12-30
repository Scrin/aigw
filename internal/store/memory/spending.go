package memory

import (
	"cmp"
	"context"
	"slices"

	"github.com/Scrin/aigw/internal/store"
)

func (o *open) Spending() store.Spending { return memSpending{o.s} }

type memSpending struct{ s *Store }

// spendingKey is what a day of spending is kept under.
type spendingKey struct{ instance, client, day, currency string }

func (m memSpending) Load(ctx context.Context, from string) ([]store.SpendingDay, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	var out []store.SpendingDay
	for _, d := range m.s.spending {
		if d.Day >= from {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b store.SpendingDay) int {
		return cmp.Or(cmp.Compare(a.Instance, b.Instance), cmp.Compare(a.Client, b.Client), cmp.Compare(a.Day, b.Day), cmp.Compare(a.Currency, b.Currency))
	})
	return out, nil
}

func (m memSpending) Save(ctx context.Context, days []store.SpendingDay, before string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	for _, d := range days {
		m.s.spending[spendingKey{d.Instance, d.Client, d.Day, d.Currency}] = d
	}
	for k := range m.s.spending {
		if k.day < before {
			delete(m.s.spending, k)
		}
	}
	return nil
}

func (m memSpending) Clear(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	m.s.spending = map[spendingKey]store.SpendingDay{}
	return nil
}
