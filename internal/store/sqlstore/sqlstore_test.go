package sqlstore

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Scrin/aigw/internal/store"
)

func TestFiles(t *testing.T) {
	ok := fstest.MapFS{"m/0002_b.sql": {Data: []byte("B")}, "m/0001_a.sql": {Data: []byte("A")}, "m/README": {}}
	files, err := Files(ok, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Version != 1 || files[1].SQL != "B" {
		t.Errorf("files %+v", files)
	}
	for name, fsys := range map[string]fstest.MapFS{
		"gap":      {"m/0001_a.sql": {}, "m/0003_c.sql": {}},
		"repeat":   {"m/0001_a.sql": {}, "m/0001_b.sql": {}},
		"bad name": {"m/first.sql": {}},
	} {
		if _, err := Files(fsys, "m"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRebind(t *testing.T) {
	pg := Dialect{Placeholder: func(n int) string { return "$" + string(rune('0'+n)) }}
	if got := pg.Rebind("a = ? AND b = ?"); got != "a = $1 AND b = $2" {
		t.Errorf("Rebind: %s", got)
	}
	if got := SQLite.Rebind("a = ?"); got != "a = ?" {
		t.Errorf("SQLite: %s", got)
	}
}

func TestSchemaNewer(t *testing.T) {
	err := SchemaNewer(3, 2, "0.5.0")
	if !errors.Is(err, store.ErrSchemaNewer) || !strings.Contains(err.Error(), "run aigw 0.5.0 or a later one") {
		t.Errorf("%v", err)
	}
}
