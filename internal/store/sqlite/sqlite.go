// Package sqlite is the SQLite store: one file that one aigw holds at a time, in pure Go (the image is built without
// cgo). It runs in WAL mode with exclusive locking, so a second aigw on the same file fails at once and a crashed
// aigw's lock goes with its process, and with synchronous=FULL, so a write aigw has confirmed survives a power loss.
package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	sqlite3 "modernc.org/sqlite"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/sqlstore"
)

//go:embed migrations/*.sql
var migrations embed.FS

// migrationFiles are the migrations Open applies; tests add to them.
var migrationFiles = func() ([]sqlstore.File, error) { return sqlstore.Files(migrations, "migrations") }

// Driver opens SQLite stores.
type Driver struct{}

var _ store.Driver = Driver{}

// Name is the driver as store.driver names it.
func (Driver) Name() string { return config.DriverSQLite }

// SQLite's result codes aigw tells apart: another connection holds the lock.
const (
	codeBusy   = 5
	codeLocked = 6
)

// Open opens the file at store.sqlite.path, creating it with mode 0600 if it's missing, takes its lock, and applies
// the migrations, copying an existing store first.
func (Driver) Open(ctx context.Context, o store.Options) (store.Store, store.OpenReport, error) {
	var rep store.OpenReport
	cfg := o.Config.Store.SQLite
	clk := o.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	log := logging.Or(o.Log)
	path := cfg.Path
	created, err := createFile(path)
	if err != nil {
		return nil, rep, err
	}
	rep.Created = created
	if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
		log.Warn("the store's file can be read by other users: chmod 600 it", "path", path, "mode", st.Mode().Perm().String())
	}
	// busy_timeout is 0 until the lock is taken, so a second aigw fails at once instead of after the timeout.
	// Exclusive locking must be set before the connection first enters WAL mode, or WAL uses shared memory (a -shm
	// file): the driver runs the _pragma list sorted by name, and _journal_mode after it.
	dsn := path + "?_pragma=busy_timeout(0)&_pragma=locking_mode(EXCLUSIVE)&_journal_mode=WAL&_synchronous=FULL&_foreign_keys=1"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, rep, err
	}
	// Exclusive locking is per connection: one connection, kept open for good, holds the lock for aigw's whole run.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	s := &sqliteStore{db: db, path: path, clk: clk}
	fail := func(err error) (store.Store, store.OpenReport, error) {
		_ = db.Close()
		return nil, rep, err
	}
	if err := s.lock(ctx); err != nil {
		return fail(err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout = "+strconv.FormatInt(cfg.BusyTimeout.D().Milliseconds(), 10)); err != nil {
		return fail(err)
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return fail(err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fail(fmt.Errorf("store.sqlite.path: %s's filesystem doesn't support SQLite's WAL mode (it's in %s mode): put the file on a local filesystem", path, mode))
	}
	files, err := migrationFiles()
	if err != nil {
		return fail(err)
	}
	have, err := sqlstore.Version(ctx, db)
	if err != nil {
		return fail(err)
	}
	if have > len(files) {
		return fail(sqlstore.SchemaNewer(have, len(files), sqlstore.AppliedBy(ctx, db, sqlstore.SQLite, have)))
	}
	if have > 0 && have < len(files) {
		b, err := s.backup(ctx, len(files))
		if err != nil {
			return fail(&store.OpError{Op: "backup", Err: fmt.Errorf("copying %s before migrating it: %w", path, err)})
		}
		rep.Backup = b
		log.Log(ctx, logging.LevelNotice, "store copied before migrating", "copy", b.Path, "from_version", have, "to_version", len(files))
	}
	applied, err := sqlstore.Apply(ctx, db, sqlstore.SQLite, files, have, o.Version, clk.Now)
	rep.Migrations = applied
	for _, m := range applied {
		log.Info("store migrated", "version", m.Version, "took", m.Took)
	}
	if err != nil {
		return fail(&store.OpError{Op: "migrate", Err: err})
	}
	if s.version, err = sqlstore.Version(ctx, db); err != nil {
		return fail(err)
	}
	if err := s.meta(ctx); err != nil {
		return fail(err)
	}
	if s.st, err = os.Stat(path); err != nil {
		return fail(err)
	}
	return s, rep, nil
}

// createFile creates the store's file with mode 0600 if it's missing, and reports whether it did. The directory must
// exist: WAL keeps its -wal file beside the database.
func createFile(path string) (bool, error) {
	dir := filepath.Dir(path)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return false, fmt.Errorf("store.sqlite.path: the directory %s doesn't exist: create it, writable by aigw (on a volume that outlives the container), or set the path elsewhere", dir)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	switch {
	case err == nil:
		return true, f.Close()
	case errors.Is(err, fs.ErrExist):
		return false, nil
	case errors.Is(err, fs.ErrPermission):
		return false, fmt.Errorf("store.sqlite.path: aigw can't create %s: make its directory writable by aigw's user, or set the path elsewhere", path)
	default:
		return false, fmt.Errorf("store.sqlite.path: creating %s: %w", path, err)
	}
}

// busy reports whether err is SQLite saying another connection holds the lock.
func busy(err error) bool {
	var se *sqlite3.Error
	if errors.As(err, &se) {
		c := se.Code() & 0xff
		return c == codeBusy || c == codeLocked
	}
	return false
}

type sqliteStore struct {
	db   *sql.DB
	path string
	clk  clock.Clock
	// st is the file as opened, so a ping can tell when it's been removed or replaced.
	st      os.FileInfo
	id      string
	created time.Time
	version int
}

// lock takes the file's lock with a write, which in exclusive locking mode the connection then holds until it closes.
func (s *sqliteStore) lock(ctx context.Context) error {
	err := func() error {
		if _, err := s.db.ExecContext(ctx, sqlstore.Bootstrap); err != nil {
			return err
		}
		var v int
		if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
			return err
		}
		// Writing the header, even with the value it has, takes the write lock.
		_, err := s.db.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(v))
		return err
	}()
	switch {
	case err == nil:
		return nil
	case busy(err):
		return &store.OpError{Op: "open", Err: store.Errorf(store.ErrLocked, "%s is held by another aigw: stop it, or give this one its own store.sqlite.path", s.path)}
	default:
		return fmt.Errorf("opening %s: %w", s.path, err)
	}
}

// backup copies the store to <path>.before-v<to>, created with mode 0600, and removes older copies: the newest is
// the one a rollback needs.
func (s *sqliteStore) backup(ctx context.Context, to int) (*store.Backup, error) {
	start := time.Now()
	dst := fmt.Sprintf("%s.before-v%d", s.path, to)
	_ = os.Remove(dst) // a copy left by a migration that failed after it
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", dst); err != nil {
		_ = os.Remove(dst)
		return nil, err
	}
	old, _ := filepath.Glob(s.path + ".before-v*")
	for _, p := range old {
		if p != dst {
			_ = os.Remove(p)
		}
	}
	return &store.Backup{Path: dst, Took: time.Since(start)}, nil
}

// meta sets the store's ID and creation time if it's new, records the open as a heartbeat, and reads them back.
func (s *sqliteStore) meta(ctx context.Context) error {
	var b [16]byte
	_, _ = rand.Read(b[:])
	now := s.clk.Now().UTC()
	for _, kv := range [][2]string{{"id", hex.EncodeToString(b[:])}, {"created", now.Format(time.RFC3339Nano)}} {
		if _, err := s.db.ExecContext(ctx, "INSERT INTO store_meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING", kv[0], kv[1]); err != nil {
			return err
		}
	}
	if err := s.heartbeat(ctx); err != nil {
		return err
	}
	var created string
	if err := s.db.QueryRowContext(ctx, "SELECT value FROM store_meta WHERE key = 'id'").Scan(&s.id); err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx, "SELECT value FROM store_meta WHERE key = 'created'").Scan(&created); err != nil {
		return err
	}
	s.created, _ = time.Parse(time.RFC3339Nano, created)
	return nil
}

func (s *sqliteStore) heartbeat(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO store_meta (key, value) VALUES ('heartbeat', ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
		s.clk.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *sqliteStore) Info() store.Info {
	return store.Info{
		Driver: config.DriverSQLite, SchemaVersion: s.version, ID: s.id, Created: s.created, Location: s.path,
	}
}

// Ping writes the heartbeat, so it fails when the store can't commit, and checks the path still names the file
// aigw has open: one deleted or replaced underneath it would take every later write nowhere.
func (s *sqliteStore) Ping(ctx context.Context) (store.PingResult, error) {
	res := store.PingResult{Size: -1}
	st, err := os.Stat(s.path)
	if err != nil {
		return res, fmt.Errorf("%s is gone: %w", s.path, err)
	}
	if !os.SameFile(st, s.st) {
		return res, fmt.Errorf("%s was replaced by another file while aigw had it open", s.path)
	}
	if err := s.heartbeat(ctx); err != nil {
		return res, fmt.Errorf("writing to %s: %w", s.path, err)
	}
	var pages, size int64
	if err := s.db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err == nil {
		if err := s.db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&size); err == nil {
			res.Size = pages * size
			if wal, err := os.Stat(s.path + "-wal"); err == nil {
				res.Size += wal.Size()
			}
		}
	}
	return res, nil
}

func (s *sqliteStore) Close() error { return s.db.Close() }
