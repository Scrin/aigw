package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	sqlite3 "modernc.org/sqlite"

	"github.com/Scrin/aigw/internal/store"
)

// errCut is what a read cut short fails with.
var errCut = errors.New("the disk failed half way")

// cutShort connects to a store whose reads fail after their first row when the query has cut in it.
type cutShort struct{ path, cut string }

func (c cutShort) Driver() driver.Driver { return &sqlite3.Driver{} }

func (c cutShort) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.path)
	if err != nil {
		return nil, err
	}
	return cutConn{conn.(sqliteConn), c.cut}, nil
}

type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ExecerContext
	driver.QueryerContext
}

type cutConn struct {
	sqliteConn
	cut string
}

func (c cutConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.sqliteConn.QueryContext(ctx, q, args)
	if err != nil || !strings.Contains(q, c.cut) {
		return rows, err
	}
	return &cutRows{Rows: rows}, nil
}

type cutRows struct {
	driver.Rows
	read bool
}

func (r *cutRows) Next(dest []driver.Value) error {
	if r.read {
		return errCut
	}
	r.read = true
	return r.Rows.Next(dest)
}

// TestReadCutShort: a read that fails part of the way is an error in every query that reads several rows, never a
// shorter answer that passes for all there is.
func TestReadCutShort(t *testing.T) {
	ctx, at := context.Background(), time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	cfg := newConfig(t)
	s, _, err := openStore(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"a", "b"} {
		_, err := s.Clients().Create(ctx, store.Client{
			Name: name, Enabled: true, Created: at, Updated: at,
			Tokens: []store.Token{{ID: name + "1", Hash: name + "1", Created: at}, {ID: name + "2", Hash: name + "2", Created: at}},
		}, store.AuditEntry{At: at, Action: "client_create", Target: name, Result: "ok"})
		must(err)
		must(s.Live().Save(ctx, "other-"+name, store.LiveBatch{Meta: store.LiveMeta{Since: at, SavedAt: at}, KeepRequests: 10}))
	}
	must(s.Live().Save(ctx, "default", store.LiveBatch{
		Meta:     store.LiveMeta{Since: at, NextID: 3, SavedAt: at},
		Requests: []store.LiveRecord{{ID: 1, Ended: at, Doc: []byte("{}")}, {ID: 2, Ended: at, Doc: []byte("{}")}},
		Groups:   []store.LiveGroup{{Kind: "client", Name: "a", Doc: []byte("{}")}, {Kind: "client", Name: "b", Doc: []byte("{}")}},
		Slots:    []store.LiveSlot{{Kind: "client", Name: "a", At: at, Doc: []byte("{}")}, {Kind: "client", Name: "b", At: at, Doc: []byte("{}")}},

		KeepRequests: 10,
	}))
	must(s.Sessions().Put(ctx, "default", []store.Session{{Key: "a", Doc: []byte("{}")}, {Key: "b", Doc: []byte("{}")}}))
	must(s.Spending().Save(ctx, []store.SpendingDay{
		{Instance: "default", Client: "a", Day: "2026-12-30", Currency: "EUR", Amount: 1},
		{Instance: "default", Client: "b", Day: "2026-12-30", Currency: "EUR", Amount: 1},
	}, "2026-12-01"))
	must(s.Close())

	clients := func(s *sqliteStore) error { _, _, err := s.Clients().List(ctx); return err }
	audit := func(s *sqliteStore) error { _, err := s.Clients().Audit(ctx, store.AuditQuery{Limit: 10}); return err }
	live := func(s *sqliteStore) error {
		_, err := s.Live().Load(ctx, "default", store.LiveQuery{Requests: 10})
		return err
	}
	sessions := func(s *sqliteStore) error { _, err := s.Sessions().Take(ctx, "default"); return err }
	spending := func(s *sqliteStore) error { _, err := s.Spending().Load(ctx, ""); return err }
	for _, tt := range []struct {
		cut  string // in the query that fails
		read func(*sqliteStore) error
	}{
		{"FROM clients ORDER BY", clients},
		{"FROM client_tokens", clients},
		{"FROM audit_log", audit},
		{"FROM live_meta WHERE instance <>", live},
		{"FROM live_requests", live},
		{"FROM live_groups", live},
		{"FROM live_slots", live},
		{"FROM ui_sessions", sessions},
		{"FROM client_spending", spending},
	} {
		t.Run(tt.cut, func(t *testing.T) {
			db := sql.OpenDB(cutShort{cfg.Store.SQLite.Path, tt.cut})
			defer db.Close()
			db.SetMaxOpenConns(1)
			if err := tt.read(&sqliteStore{db: db}); !errors.Is(err, errCut) {
				t.Errorf("got %v, want the read's error", err)
			}
		})
	}

	// Sessions are deleted as they're taken: when the read failed, they must still be there.
	s, _, err = openStore(t, cfg)
	must(err)
	defer s.Close()
	if kept, err := s.Sessions().Take(ctx, "default"); err != nil || len(kept) != 2 {
		t.Errorf("sessions after a failed read: %+v %v", kept, err)
	}
}
