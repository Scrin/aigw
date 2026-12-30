package sqlite

import (
	"context"
	"database/sql"

	"github.com/Scrin/aigw/internal/store"
)

func (s *sqliteStore) Spending() store.Spending { return spendingStore{s.db} }

type spendingStore struct{ db *sql.DB }

func (s spendingStore) Load(ctx context.Context, from string) ([]store.SpendingDay, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT instance, client, day, currency, amount, uncounted FROM client_spending
		WHERE day >= ? ORDER BY instance, client, day, currency`, from)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []store.SpendingDay
	for rows.Next() {
		var d store.SpendingDay
		if err := rows.Scan(&d.Instance, &d.Client, &d.Day, &d.Currency, &d.Amount, &d.Uncounted); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s spendingStore) Save(ctx context.Context, days []store.SpendingDay, before string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, d := range days {
		if _, err := tx.ExecContext(ctx, `INSERT INTO client_spending (instance, client, day, currency, amount, uncounted)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (instance, client, day, currency)
			DO UPDATE SET amount = excluded.amount, uncounted = excluded.uncounted`,
			d.Instance, d.Client, d.Day, d.Currency, d.Amount, d.Uncounted); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM client_spending WHERE day < ?", before); err != nil {
		return err
	}
	return tx.Commit()
}

func (s spendingStore) Clear(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM client_spending")
	return err
}
