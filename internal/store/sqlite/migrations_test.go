package sqlite

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/sqlstore"
)

// storeAt makes a store as an aigw at an earlier schema version left it, with rows of its own.
func storeAt(t *testing.T, cfg *config.Config, version int, rows string) {
	t.Helper()
	orig := migrationFiles
	migrationFiles = func() ([]sqlstore.File, error) {
		files, err := orig()
		if err != nil {
			return nil, err
		}
		return files[:version], nil
	}
	s, _, err := openStore(t, cfg)
	migrationFiles = orig
	if err != nil {
		t.Fatal(err)
	}
	if v := s.Info().SchemaVersion; v != version {
		t.Fatalf("opened at version %d", v)
	}
	_ = s.Close()
	db, err := sql.Open("sqlite", cfg.Store.SQLite.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(rows); err != nil {
		t.Fatal(err)
	}
}

// migrated opens the store with every migration and returns the one client it keeps.
func migrated(t *testing.T, cfg *config.Config, from int) store.Client {
	t.Helper()
	s, rep, err := openStore(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(rep.Migrations) != store.SchemaVersion-from || rep.Migrations[0].Version != from+1 || rep.Backup == nil {
		t.Errorf("migrations %+v, copy %+v", rep.Migrations, rep.Backup)
	}
	got, _, err := s.Clients().List(context.Background())
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if days, err := s.Spending().Load(context.Background(), ""); err != nil || len(days) != 0 {
		t.Errorf("spending in a store that never kept any: %+v %v", days, err)
	}
	return got[0]
}

// TestClientsKeepNoModelRestriction: a store at version 3, the last without model patterns, migrates with its clients
// as they were: no list, so no restriction.
func TestClientsKeepNoModelRestriction(t *testing.T) {
	cfg := newConfig(t)
	storeAt(t, cfg, 3, `INSERT INTO clients (name, description, enabled, backends, forward_usage, created_at, created_by,
		updated_at, updated_by, revision) VALUES ('old', '', 1, '["ollama"]', '', 0, 'admin', 0, 'admin', 1)`)
	c := migrated(t, cfg, 3)
	if c.ModelsInclude != nil || c.ModelsExclude != nil || len(c.Backends) != 1 {
		t.Errorf("the kept client came back as %+v", c)
	}
}

// TestClientsKeepNoSpendingLimit: a store at version 4, the last without spending limits, migrates with its clients as
// they were, their model patterns included, and without a limit.
func TestClientsKeepNoSpendingLimit(t *testing.T) {
	cfg := newConfig(t)
	storeAt(t, cfg, 4, `INSERT INTO clients (name, description, enabled, models_exclude, forward_usage, created_at, created_by,
		updated_at, updated_by, revision) VALUES ('old', '', 1, '["*/big*"]', '', 0, 'admin', 0, 'admin', 1)`)
	c := migrated(t, cfg, 4)
	if c.Spending != nil || len(c.ModelsExclude) != 1 {
		t.Errorf("the kept client came back as %+v", c)
	}
}
