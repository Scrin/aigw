package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	sqlite3 "modernc.org/sqlite"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
)

func (s *sqliteStore) Clients() store.Clients { return clientStore{s.db} }

type clientStore struct{ db *sql.DB }

// codeConstraint is SQLite's result code for a broken constraint: here, a name, token hash or username taken.
const codeConstraint = 19

func constraint(err error) bool {
	var se *sqlite3.Error
	return errors.As(err, &se) && se.Code()&0xff == codeConstraint
}

func nullInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullBool(p *bool) any {
	if p == nil {
		return nil
	}
	if *p {
		return 1
	}
	return 0
}

func (c clientStore) List(ctx context.Context) ([]store.Client, int64, error) {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback() }()
	rev, err := revision(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, description, enabled, backends, models_include, models_exclude,
		max_request_body, forward_usage, sees_costs, spending_limits, basic_username, basic_password_hash, created_at,
		created_by, updated_at, updated_by, revision FROM clients ORDER BY name`)
	if err != nil {
		return nil, 0, err
	}
	var out []store.Client
	byName := map[string]int{}
	for rows.Next() {
		var cl store.Client
		var enabled int
		var backends, include, exclude, spending, user, hash sql.NullString
		var maxBody sql.NullInt64
		var sees sql.NullInt64
		var created, updated int64
		if err := rows.Scan(&cl.Name, &cl.Description, &enabled, &backends, &include, &exclude, &maxBody, &cl.ForwardUsage,
			&sees, &spending, &user, &hash, &created, &cl.CreatedBy, &updated, &cl.UpdatedBy, &cl.Revision); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		cl.Enabled = enabled != 0
		for _, l := range []struct {
			what string
			col  sql.NullString
			to   *[]string
		}{{"backends", backends, &cl.Backends}, {"models_include", include, &cl.ModelsInclude}, {"models_exclude", exclude, &cl.ModelsExclude}} {
			list, err := jsonList(l.col)
			if err != nil {
				_ = rows.Close()
				return nil, 0, fmt.Errorf("client %s's %s: %w", cl.Name, l.what, err)
			}
			*l.to = list
		}
		if spending.Valid {
			cl.Spending = &config.SpendingLimits{}
			if err := json.Unmarshal([]byte(spending.String), cl.Spending); err != nil {
				_ = rows.Close()
				return nil, 0, fmt.Errorf("client %s's spending_limits: %w", cl.Name, err)
			}
		}
		if maxBody.Valid {
			cl.MaxRequestBody = &maxBody.Int64
		}
		if sees.Valid {
			b := sees.Int64 != 0
			cl.SeesCosts = &b
		}
		if user.Valid {
			cl.Basic = &store.Basic{Username: user.String, PasswordHash: hash.String}
		}
		cl.Created, cl.Updated = fromMS(created), fromMS(updated)
		byName[cl.Name] = len(out)
		out = append(out, cl)
	}
	if err := rows.Close(); err != nil {
		return nil, 0, err
	}
	rows, err = tx.QueryContext(ctx, "SELECT id, client, hash, label, created_at, created_by FROM client_tokens ORDER BY client, created_at, id")
	if err != nil {
		return nil, 0, err
	}
	for rows.Next() {
		var t store.Token
		var client string
		var created int64
		if err := rows.Scan(&t.ID, &client, &t.Hash, &t.Label, &created, &t.CreatedBy); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		t.Created = fromMS(created)
		if i, ok := byName[client]; ok {
			out[i].Tokens = append(out[i].Tokens, t)
		}
	}
	return out, rev, rows.Close()
}

// jsonList reads a list kept as a JSON array: nil for NULL, and never nil for an array, even an empty one, so a list
// kept empty stays one.
func jsonList(col sql.NullString) ([]string, error) {
	if !col.Valid {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(col.String), &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// jsonValue is a list to keep as a JSON array, or NULL for nil.
func jsonValue(list []string) any {
	if list == nil {
		return nil
	}
	b, _ := json.Marshal(list)
	return string(b)
}

// limitsValue is spending limits to keep as JSON, or NULL for nil.
func limitsValue(l *config.SpendingLimits) any {
	if l == nil {
		return nil
	}
	b, _ := json.Marshal(l)
	return string(b)
}

type querier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

func revision(ctx context.Context, q querier) (int64, error) {
	var v int64
	err := q.QueryRowContext(ctx, "SELECT value FROM store_revisions WHERE name = 'clients'").Scan(&v)
	return v, err
}

func (c clientStore) Revision(ctx context.Context) (int64, error) { return revision(ctx, c.db) }

// write runs f in a transaction that bumps the clients' revision and records the audit entry; a broken constraint is
// ErrConflict.
func (c clientStore) write(ctx context.Context, a store.AuditEntry, f func(tx *sql.Tx) error) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := f(tx); err != nil {
		if constraint(err) {
			return store.Errorf(store.ErrConflict, "a client with that name, token or username is kept already")
		}
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE store_revisions SET value = value + 1 WHERE name = 'clients'"); err != nil {
		return err
	}
	if err := record(ctx, tx, a); err != nil {
		return err
	}
	return tx.Commit()
}

type execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

func record(ctx context.Context, tx execer, a store.AuditEntry) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (at, user, via, client_address, action, target, result, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, ms(a.At), a.User, a.Via, a.ClientAddress, a.Action, a.Target, a.Result, a.Detail)
	return err
}

// put writes a client's row and tokens, replacing its tokens.
func put(ctx context.Context, tx *sql.Tx, cl store.Client, insert bool) error {
	var user, hash any
	if cl.Basic != nil {
		user, hash = cl.Basic.Username, cl.Basic.PasswordHash
	}
	enabled := 0
	if cl.Enabled {
		enabled = 1
	}
	args := []any{
		cl.Description, enabled, jsonValue(cl.Backends), jsonValue(cl.ModelsInclude), jsonValue(cl.ModelsExclude),
		nullInt(cl.MaxRequestBody), cl.ForwardUsage, nullBool(cl.SeesCosts), limitsValue(cl.Spending), user, hash,
		ms(cl.Updated), cl.UpdatedBy, cl.Revision,
	}
	if insert {
		if _, err := tx.ExecContext(ctx, `INSERT INTO clients (description, enabled, backends, models_include, models_exclude,
			max_request_body, forward_usage, sees_costs, spending_limits, basic_username, basic_password_hash, updated_at,
			updated_by, revision, name, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			append(args, cl.Name, ms(cl.Created), cl.CreatedBy)...); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE clients SET description = ?, enabled = ?, backends = ?, models_include = ?,
			models_exclude = ?, max_request_body = ?, forward_usage = ?, sees_costs = ?, spending_limits = ?,
			basic_username = ?, basic_password_hash = ?, updated_at = ?, updated_by = ?, revision = ? WHERE name = ?`, append(args, cl.Name)...); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM client_tokens WHERE client = ?", cl.Name); err != nil {
			return err
		}
	}
	for _, t := range cl.Tokens {
		if _, err := tx.ExecContext(ctx, "INSERT INTO client_tokens (id, client, hash, label, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?)",
			t.ID, cl.Name, t.Hash, t.Label, ms(t.Created), t.CreatedBy); err != nil {
			return err
		}
	}
	return nil
}

func (c clientStore) Create(ctx context.Context, cl store.Client, a store.AuditEntry) (store.Client, error) {
	cl.Revision = 1
	err := c.write(ctx, a, func(tx *sql.Tx) error { return put(ctx, tx, cl, true) })
	return cl, err
}

// current is a client's revision in the transaction, or ErrNotFound.
func current(ctx context.Context, tx *sql.Tx, name string) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, "SELECT revision FROM clients WHERE name = ?", name).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, store.Errorf(store.ErrNotFound, "no client %q is kept", name)
	}
	return rev, err
}

func stale(name string, have, want int64) error {
	return store.Errorf(store.ErrConflict, "client %s changed since it was read (revision %d, not %d): read it again", name, have, want)
}

func (c clientStore) Update(ctx context.Context, cl store.Client, ifRevision int64, a store.AuditEntry) (store.Client, error) {
	cl.Revision = ifRevision + 1
	err := c.write(ctx, a, func(tx *sql.Tx) error {
		rev, err := current(ctx, tx, cl.Name)
		if err != nil {
			return err
		}
		if rev != ifRevision {
			return stale(cl.Name, rev, ifRevision)
		}
		return put(ctx, tx, cl, false)
	})
	return cl, err
}

func (c clientStore) Delete(ctx context.Context, name string, ifRevision int64, a store.AuditEntry) error {
	return c.write(ctx, a, func(tx *sql.Tx) error {
		rev, err := current(ctx, tx, name)
		if err != nil {
			return err
		}
		if rev != ifRevision {
			return stale(name, rev, ifRevision)
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM clients WHERE name = ?", name)
		return err
	})
}

func (c clientStore) Record(ctx context.Context, a store.AuditEntry) error {
	return record(ctx, c.db, a)
}

func (c clientStore) Audit(ctx context.Context, q store.AuditQuery) ([]store.AuditEntry, error) {
	before := q.Before
	if before <= 0 {
		before = 1 << 62
	}
	rows, err := c.db.QueryContext(ctx, `SELECT id, at, user, via, client_address, action, target, result, detail FROM audit_log
		WHERE id < ? ORDER BY id DESC LIMIT ?`, before, q.Limit)
	if err != nil {
		return nil, err
	}
	var out []store.AuditEntry
	for rows.Next() {
		var a store.AuditEntry
		var at int64
		if err := rows.Scan(&a.ID, &at, &a.User, &a.Via, &a.ClientAddress, &a.Action, &a.Target, &a.Result, &a.Detail); err != nil {
			_ = rows.Close()
			return nil, err
		}
		a.At = fromMS(at)
		out = append(out, a)
	}
	return out, rows.Close()
}

func (c clientStore) PruneAudit(ctx context.Context, before time.Time) (int, error) {
	res, err := c.db.ExecContext(ctx, "DELETE FROM audit_log WHERE at < ?", ms(before))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
