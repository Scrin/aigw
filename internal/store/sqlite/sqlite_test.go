package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/sqlstore"
	"github.com/Scrin/aigw/internal/store/storetest"
)

func newConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Store.Driver = config.DriverSQLite
	cfg.Store.SQLite.Path = filepath.Join(t.TempDir(), "aigw.db")
	return cfg
}

func TestConformance(t *testing.T) {
	storetest.Run(t, storetest.Harness{
		New: func(t *testing.T) (store.Driver, *config.Config) { return Driver{}, newConfig(t) },
		SetSchemaVersion: func(t *testing.T, cfg *config.Config, v int) {
			db, err := sql.Open("sqlite", cfg.Store.SQLite.Path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec("INSERT INTO schema_migrations (version, applied_at, aigw_version) VALUES (?, 0, '9.9.9')", v); err != nil {
				t.Fatal(err)
			}
		},
	})
}

func openStore(t *testing.T, cfg *config.Config) (store.Store, store.OpenReport, error) {
	t.Helper()
	return Driver{}.Open(context.Background(), store.Options{Config: cfg, Version: "test", Clock: clock.Real{}})
}

// TestFileMode: the file and its -wal are 0600 whatever the umask, and exclusive locking needs no shared memory (no
// -shm file), for a new store and an existing one reopened.
func TestFileMode(t *testing.T) {
	cfg := newConfig(t)
	old := syscallUmask(0o002)
	defer syscallUmask(old)
	for _, when := range []string{"new", "reopened"} {
		s, _, err := openStore(t, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Ping(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{cfg.Store.SQLite.Path, cfg.Store.SQLite.Path + "-wal"} {
			st, err := os.Stat(p)
			if err != nil {
				t.Fatalf("%s store: %v", when, err)
			}
			if st.Mode().Perm() != 0o600 {
				t.Errorf("%s store: %s has mode %v, want 0600", when, filepath.Base(p), st.Mode().Perm())
			}
		}
		if _, err := os.Stat(cfg.Store.SQLite.Path + "-shm"); err == nil {
			t.Errorf("%s store: an -shm file exists: exclusive locking shouldn't need shared memory", when)
		}
		var mode string
		if err := s.(*sqliteStore).db.QueryRow("PRAGMA locking_mode").Scan(&mode); err != nil || mode != "exclusive" {
			t.Errorf("%s store: locking_mode %q (%v)", when, mode, err)
		}
		_ = s.Close()
	}
}

func TestMissingDirectory(t *testing.T) {
	cfg := newConfig(t)
	cfg.Store.SQLite.Path = filepath.Join(t.TempDir(), "nowhere", "aigw.db")
	_, _, err := openStore(t, cfg)
	if err == nil || !strings.Contains(err.Error(), "doesn't exist: create it") {
		t.Fatalf("a missing directory: %v", err)
	}
}

func TestSecondOpenFailsAtOnce(t *testing.T) {
	cfg := newConfig(t)
	s, _, err := openStore(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	// The store exists now; the first open only reads it, and still holds it.
	s, _, err = openStore(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Now()
	_, _, err = openStore(t, cfg)
	if !errors.Is(err, store.ErrLocked) {
		t.Fatalf("a second open: %v, want ErrLocked", err)
	}
	var oe *store.OpError
	if !errors.As(err, &oe) || oe.Op != "open" {
		t.Errorf("a lock is counted under open: %v", err)
	}
	if took := time.Since(start); took > cfg.Store.SQLite.BusyTimeout.D()/2 {
		t.Errorf("a second open took %v: it should fail at once, not wait out the busy timeout", took)
	}
}

func TestCopyBeforeMigrating(t *testing.T) {
	cfg := newConfig(t)
	s, rep, err := openStore(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Backup != nil {
		t.Error("a new store was copied")
	}
	_ = s.Close()
	n := store.SchemaVersion
	stale := fmt.Sprintf("%s.before-v%d", cfg.Store.SQLite.Path, n)
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := migrationFiles
	defer func() { migrationFiles = orig }()
	migrationFiles = func() ([]sqlstore.File, error) {
		files, err := orig()
		if err != nil {
			return nil, err
		}
		return append(files, sqlstore.File{Version: len(files) + 1, Name: "9999_more.sql", SQL: "CREATE TABLE more (x INTEGER)"}), nil
	}
	s, rep, err = openStore(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if rep.Backup == nil || rep.Backup.Path != fmt.Sprintf("%s.before-v%d", cfg.Store.SQLite.Path, n+1) {
		t.Fatalf("the copy: %+v", rep.Backup)
	}
	if len(rep.Migrations) != 1 || rep.Migrations[0].Version != n+1 {
		t.Errorf("migrations applied: %+v", rep.Migrations)
	}
	if s.Info().SchemaVersion != n+1 {
		t.Errorf("schema version %d, want %d", s.Info().SchemaVersion, n+1)
	}
	st, err := os.Stat(rep.Backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("the copy has mode %v, want 0600", st.Mode().Perm())
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("an older copy was kept")
	}
	// The copy is the store as it was.
	db, err := sql.Open("sqlite", rep.Backup.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if v, err := sqlstore.Version(context.Background(), db); err != nil || v != n {
		t.Errorf("the copy's version %d (%v), want %d", v, err, n)
	}
}

func TestPingFindsTheFileGone(t *testing.T) {
	for _, tc := range []struct {
		name string
		do   func(path string) error
		want string
	}{
		{"removed", os.Remove, "is gone"},
		{"replaced", func(path string) error {
			if err := os.Remove(path); err != nil {
				return err
			}
			return os.WriteFile(path, nil, 0o600)
		}, "was replaced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := newConfig(t)
			s, _, err := openStore(t, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if _, err := s.Ping(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := tc.do(cfg.Store.SQLite.Path); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ping: %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPingReportsSize(t *testing.T) {
	s, _, err := openStore(t, newConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	res, err := s.Ping(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Size <= 0 {
		t.Errorf("size %d", res.Size)
	}
}

func TestBusyTimeoutApplied(t *testing.T) {
	cfg := newConfig(t)
	cfg.Store.SQLite.BusyTimeout = config.Duration(1234 * time.Millisecond)
	s, _, err := openStore(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var ms int
	if err := s.(*sqliteStore).db.QueryRow("PRAGMA busy_timeout").Scan(&ms); err != nil {
		t.Fatal(err)
	}
	if ms != 1234 {
		t.Errorf("busy_timeout %d, want 1234", ms)
	}
}
