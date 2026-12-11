package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Scrin/aigw/internal/store"
)

func (s *sqliteStore) Live() store.Live         { return liveStore{s.db} }
func (s *sqliteStore) Sessions() store.Sessions { return sessionStore{s.db} }

type liveStore struct{ db *sql.DB }

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMS(n int64) time.Time { return time.UnixMilli(n).UTC() }

func (l liveStore) Load(ctx context.Context, instance string, q store.LiveQuery) (store.LiveState, error) {
	var st store.LiveState
	var since, next, res, saved int64
	err := l.db.QueryRowContext(ctx, "SELECT since, next_id, resolution_ms, saved_at FROM live_meta WHERE instance = ?", instance).
		Scan(&since, &next, &res, &saved)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return st, err
	default:
		st.Found = true
		st.Meta = store.LiveMeta{Since: fromMS(since), NextID: uint64(next), Resolution: time.Duration(res) * time.Millisecond, SavedAt: fromMS(saved)} //nolint:gosec // an ID the store was given
	}
	others, err := l.db.QueryContext(ctx, "SELECT instance FROM live_meta WHERE instance <> ? ORDER BY instance", instance)
	if err != nil {
		return st, err
	}
	for others.Next() {
		var o string
		if err := others.Scan(&o); err != nil {
			_ = others.Close()
			return st, err
		}
		st.Others = append(st.Others, o)
	}
	if err := others.Close(); err != nil {
		return st, err
	}
	if !st.Found {
		return st, nil
	}
	// The newest q.Requests, oldest first.
	rows, err := l.db.QueryContext(ctx, `SELECT id, ended_at, doc FROM (
		SELECT id, ended_at, doc FROM live_requests WHERE instance = ? AND ended_at > ? ORDER BY ended_at DESC, id DESC LIMIT ?
	) ORDER BY ended_at, id`, instance, ms(q.EndedAfter), q.Requests)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var r store.LiveRecord
		var id, ended int64
		if err := rows.Scan(&id, &ended, &r.Doc); err != nil {
			_ = rows.Close()
			return st, err
		}
		r.ID, r.Ended = uint64(id), fromMS(ended) //nolint:gosec // an ID the store was given
		st.Requests = append(st.Requests, r)
	}
	if err := rows.Close(); err != nil {
		return st, err
	}
	rows, err = l.db.QueryContext(ctx, "SELECT kind, name, doc FROM live_groups WHERE instance = ? ORDER BY kind, name", instance)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var g store.LiveGroup
		if err := rows.Scan(&g.Kind, &g.Name, &g.Doc); err != nil {
			_ = rows.Close()
			return st, err
		}
		st.Groups = append(st.Groups, g)
	}
	if err := rows.Close(); err != nil {
		return st, err
	}
	rows, err = l.db.QueryContext(ctx, "SELECT kind, name, at, doc FROM live_slots WHERE instance = ? AND at >= ? ORDER BY kind, name, at",
		instance, ms(q.SlotsAfter))
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var sl store.LiveSlot
		var at int64
		if err := rows.Scan(&sl.Kind, &sl.Name, &at, &sl.Doc); err != nil {
			_ = rows.Close()
			return st, err
		}
		sl.At = fromMS(at)
		st.Slots = append(st.Slots, sl)
	}
	return st, rows.Close()
}

func (l liveStore) Save(ctx context.Context, instance string, b store.LiveBatch) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	exec := func(q string, args ...any) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	}
	m := b.Meta
	if err := exec(`INSERT INTO live_meta (instance, since, next_id, resolution_ms, saved_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (instance) DO UPDATE SET since = excluded.since, next_id = excluded.next_id,
		resolution_ms = excluded.resolution_ms, saved_at = excluded.saved_at`,
		instance, ms(m.Since), int64(m.NextID), m.Resolution.Milliseconds(), ms(m.SavedAt)); err != nil { //nolint:gosec // IDs stay far below 2^63
		return err
	}
	for _, r := range b.Requests {
		if err := exec(`INSERT INTO live_requests (instance, id, ended_at, doc) VALUES (?, ?, ?, ?)
			ON CONFLICT (instance, id) DO UPDATE SET ended_at = excluded.ended_at, doc = excluded.doc`,
			instance, int64(r.ID), ms(r.Ended), r.Doc); err != nil { //nolint:gosec // IDs stay far below 2^63
			return err
		}
	}
	if b.AllGroups {
		if err := exec("DELETE FROM live_groups WHERE instance = ?", instance); err != nil {
			return err
		}
	}
	for _, g := range b.Groups {
		if err := exec(`INSERT INTO live_groups (instance, kind, name, doc) VALUES (?, ?, ?, ?)
			ON CONFLICT (instance, kind, name) DO UPDATE SET doc = excluded.doc`, instance, g.Kind, g.Name, g.Doc); err != nil {
			return err
		}
	}
	for _, sl := range b.Slots {
		if err := exec(`INSERT INTO live_slots (instance, kind, name, at, doc) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (instance, kind, name, at) DO UPDATE SET doc = excluded.doc`, instance, sl.Kind, sl.Name, ms(sl.At), sl.Doc); err != nil {
			return err
		}
	}
	if b.KeepRequests > 0 {
		if err := exec(`DELETE FROM live_requests WHERE instance = ? AND id NOT IN (
			SELECT id FROM live_requests WHERE instance = ? ORDER BY ended_at DESC, id DESC LIMIT ?)`, instance, instance, b.KeepRequests); err != nil {
			return err
		}
	}
	for kind, before := range b.SlotsBefore {
		if err := exec("DELETE FROM live_slots WHERE instance = ? AND kind = ? AND at < ?", instance, kind, ms(before)); err != nil {
			return err
		}
	}
	if !b.EndedBefore.IsZero() {
		if err := exec("DELETE FROM live_requests WHERE ended_at < ?", ms(b.EndedBefore)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (l liveStore) Reset(ctx context.Context, instance string) error {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		"DELETE FROM live_meta WHERE instance = ?", "DELETE FROM live_requests WHERE instance = ?",
		"DELETE FROM live_groups WHERE instance = ?", "DELETE FROM live_slots WHERE instance = ?",
	} {
		if _, err := tx.ExecContext(ctx, q, instance); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type sessionStore struct{ db *sql.DB }

func (s sessionStore) Put(ctx context.Context, instance string, ss []store.Session) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM ui_sessions WHERE instance = ?", instance); err != nil {
		return err
	}
	for _, x := range ss {
		if _, err := tx.ExecContext(ctx, "INSERT INTO ui_sessions (instance, key, doc) VALUES (?, ?, ?)", instance, x.Key, x.Doc); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s sessionStore) Take(ctx context.Context, instance string) ([]store.Session, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, "SELECT key, doc FROM ui_sessions WHERE instance = ? ORDER BY key", instance)
	if err != nil {
		return nil, err
	}
	var out []store.Session
	for rows.Next() {
		var x store.Session
		if err := rows.Scan(&x.Key, &x.Doc); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, x)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM ui_sessions WHERE instance = ?", instance); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

func (s sessionStore) Clear(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM ui_sessions")
	return err
}
