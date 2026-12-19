package sqlite

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Scrin/aigw/internal/store/sqlstore"
)

// TestClientsKeepNoModelRestriction: a store at version 3, the last without model patterns, migrates to 4 with its
// clients as they were: no list, so no restriction.
func TestClientsKeepNoModelRestriction(t *testing.T) {
	cfg := newConfig(t)
	orig := migrationFiles
	migrationFiles = func() ([]sqlstore.File, error) {
		files, err := orig()
		if err != nil {
			return nil, err
		}
		return files[:3], nil
	}
	s, _, err := openStore(t, cfg)
	migrationFiles = orig
	if err != nil {
		t.Fatal(err)
	}
	if v := s.Info().SchemaVersion; v != 3 {
		t.Fatalf("opened at version %d", v)
	}
	_ = s.Close()
	db, err := sql.Open("sqlite", cfg.Store.SQLite.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO clients (name, description, enabled, backends, forward_usage, created_at, created_by,
		updated_at, updated_by, revision) VALUES ('old', '', 1, '["ollama"]', '', 0, 'admin', 0, 'admin', 1)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, rep, err := openStore(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(rep.Migrations) != 1 || rep.Migrations[0].Version != 4 || rep.Backup == nil {
		t.Errorf("migrations %+v, copy %+v", rep.Migrations, rep.Backup)
	}
	got, _, err := s.Clients().List(context.Background())
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].ModelsInclude != nil || got[0].ModelsExclude != nil || len(got[0].Backends) != 1 {
		t.Errorf("the kept client came back as %+v", got[0])
	}
}
