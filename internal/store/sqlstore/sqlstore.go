// Package sqlstore is what SQL providers share, on database/sql: the migration runner over numbered, embedded files,
// and a small dialect for what SQL databases spell differently. A provider brings its driver, its dialect and its
// migration files; a provider that isn't SQL implements internal/store's interfaces without this package.
package sqlstore

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Scrin/aigw/internal/store"
)

// Dialect is what one SQL database spells its own way.
type Dialect struct {
	// Name is the database, as errors name it.
	Name string
	// Placeholder is the n-th (from 1) bind parameter: ? for SQLite, $n for PostgreSQL.
	Placeholder func(n int) string
}

// Rebind turns a query written with ? placeholders into the dialect's.
func (d Dialect) Rebind(q string) string {
	if d.Placeholder == nil {
		return q
	}
	var b strings.Builder
	n := 0
	for _, r := range q {
		if r == '?' {
			n++
			b.WriteString(d.Placeholder(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// SQLite is SQLite's dialect.
var SQLite = Dialect{Name: "SQLite"}

// File is one migration: its version, from its name (0001_meta.sql is version 1), and its statements.
type File struct {
	Version int
	Name    string
	SQL     string
}

// Files reads the migrations in dir of fsys: files named NNNN_what.sql, numbered from 1 without gaps, so a version
// means the same schema in every provider.
func Files(fsys fs.FS, dir string) ([]File, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	var out []File
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		num, _, ok := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || v < 1 {
			return nil, fmt.Errorf("migration %s isn't named NNNN_what.sql", e.Name())
		}
		b, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, File{Version: v, Name: e.Name(), SQL: string(b)})
	}
	slices.SortFunc(out, func(a, b File) int { return a.Version - b.Version })
	for i, f := range out {
		if f.Version != i+1 {
			return nil, fmt.Errorf("migration %s: want version %d next, without gaps or repeats", f.Name, i+1)
		}
	}
	return out, nil
}

// Bootstrap creates the table the runner records migrations in, if it isn't there.
const Bootstrap = `CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	applied_at BIGINT NOT NULL,
	aigw_version TEXT NOT NULL
)`

// Version is the store's schema version: the newest migration applied, 0 for a new store.
func Version(ctx context.Context, db *sql.DB) (int, error) {
	var v sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&v); err != nil {
		return 0, err
	}
	return int(v.Int64), nil
}

// AppliedBy is the aigw version that applied a migration, "" if the store doesn't record it.
func AppliedBy(ctx context.Context, db *sql.DB, d Dialect, version int) string {
	var s string
	_ = db.QueryRowContext(ctx, d.Rebind("SELECT aigw_version FROM schema_migrations WHERE version = ?"), version).Scan(&s)
	return s
}

// Apply applies the migrations after from, each in its own transaction with its record, and returns what it applied.
func Apply(ctx context.Context, db *sql.DB, d Dialect, files []File, from int, aigwVersion string, now func() time.Time) ([]store.Migration, error) {
	var out []store.Migration
	for _, f := range files {
		if f.Version <= from {
			continue
		}
		start := time.Now()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return out, err
		}
		if _, err := tx.ExecContext(ctx, f.SQL); err != nil {
			_ = tx.Rollback()
			return out, fmt.Errorf("migration %s: %w", f.Name, err)
		}
		if _, err := tx.ExecContext(ctx, d.Rebind("INSERT INTO schema_migrations (version, applied_at, aigw_version) VALUES (?, ?, ?)"),
			f.Version, now().UnixMilli(), aigwVersion); err != nil {
			_ = tx.Rollback()
			return out, fmt.Errorf("migration %s: recording it: %w", f.Name, err)
		}
		if err := tx.Commit(); err != nil {
			return out, fmt.Errorf("migration %s: %w", f.Name, err)
		}
		out = append(out, store.Migration{Version: f.Version, Took: time.Since(start)})
	}
	return out, nil
}

// SchemaNewer is the error for a store a later aigw migrated: what it is, what this aigw knows, and what to do.
func SchemaNewer(have, know int, by string) error {
	release := "the aigw release that brought it"
	if by != "" {
		release = "aigw " + by
	}
	return fmt.Errorf("%w: it's at version %d, and this aigw knows up to %d: run %s or a later one, or restore the copy taken before that upgrade",
		store.ErrSchemaNewer, have, know, release)
}
