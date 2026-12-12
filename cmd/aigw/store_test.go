package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/sqlite"
	"github.com/Scrin/aigw/internal/store/storetest"
)

// TestServeWithoutStoreWritesNothing: without a store, a whole run of aigw leaves its working directory as it found
// it: no database, no -wal file, nothing.
func TestServeWithoutStoreWritesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	_, _, logs, stop := startServer(t, testConfig(auth.HashToken("aigw_metrics")))
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("a run without a store wrote %v", entries)
	}
	if strings.Contains(logs.String(), `"component":"store"`) {
		t.Error("the store logged without a store")
	}
}

func storeConfig(path string) string {
	return testConfig(auth.HashToken("aigw_metrics")) + "store: { driver: sqlite, sqlite: { path: " + path + " } }\n"
}

// TestServeWithStore: aigw creates and opens the store and serves; a second aigw on the same file stops at startup,
// saying another holds it; the first still serves, and closes the store when it stops.
func TestServeWithStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aigw.db")
	api, _, logs, stop := startServer(t, storeConfig(path))
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the store's file: %v %v", st, err)
	}
	if !strings.Contains(logs.String(), `"msg":"store opened"`) {
		t.Errorf("no store opened line:\n%s", logs)
	}
	err := runStore(t, storeConfig(path))
	if err == nil || !strings.Contains(err.Error(), "held by another aigw") {
		t.Errorf("a second aigw on the same store: %v", err)
	}
	if code, _, _ := get(t, "http://"+api+"/healthz", ""); code != 200 {
		t.Errorf("healthz: %d", code)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// Closed: another aigw may have it now.
	_, _, _, stop = startServer(t, storeConfig(path))
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}

// TestServeStoreCantOpen: a store that can't be opened stops aigw at startup with a CRITICAL line and an error that
// says what to change.
func TestServeStoreCantOpen(t *testing.T) {
	logs := &syncBuffer{}
	err := runStoreLogs(t, storeConfig(filepath.Join(t.TempDir(), "missing", "aigw.db")), logs)
	if err == nil || !strings.Contains(err.Error(), "doesn't exist: create it") {
		t.Errorf("a store in a missing directory: %v", err)
	}
	if !strings.Contains(logs.String(), `"level":"CRITICAL","msg":"store unavailable"`) {
		t.Errorf("no CRITICAL line:\n%s", logs)
	}
}

// runStore runs aigw serve until it returns, which with a store it can't open it does at once.
func runStore(t *testing.T, yaml string) error {
	t.Helper()
	return runStoreLogs(t, yaml, &syncBuffer{})
}

func runStoreLogs(t *testing.T, yaml string, logs *syncBuffer) error {
	t.Helper()
	file := filepath.Join(t.TempDir(), "aigw.yaml")
	if err := os.WriteFile(file, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := config.Env{Getenv: func(string) string { return "" }, ReadFile: os.ReadFile}
	return runServer(ctx, file, e, logs, hooks{listening: func(server.Addrs) { cancel() }})
}

// TestServeStoreClientsUnreadable: with store.clients, clients the store can't give back stop aigw at startup with a
// CRITICAL line, though the store itself works; no line says aigw starts without them.
func TestServeStoreClientsUnreadable(t *testing.T) {
	faulty := &storetest.Faulty{Driver: sqlite.Driver{}}
	faulty.FailClientLoads(errors.New("a record that can't be read"))
	yaml := testConfig(auth.HashToken("aigw_metrics")) + "store: { driver: sqlite, sqlite: { path: " +
		filepath.Join(t.TempDir(), "aigw.db") + " }, clients: { enabled: true } }\n"
	file := filepath.Join(t.TempDir(), "aigw.yaml")
	if err := os.WriteFile(file, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logs := &syncBuffer{}
	e := config.Env{Getenv: func(string) string { return "" }, ReadFile: os.ReadFile}
	err := runServer(ctx, file, e, logs, hooks{listening: func(server.Addrs) { cancel() }, drivers: []store.Driver{faulty}})
	if err == nil || !strings.Contains(err.Error(), "reading the clients made in the web UI") {
		t.Errorf("unreadable clients: %v", err)
	}
	if !strings.Contains(logs.String(), `"level":"CRITICAL","msg":"the store's clients can't be read"`) {
		t.Errorf("no CRITICAL line:\n%s", logs)
	}
	if strings.Contains(logs.String(), "starting without it") {
		t.Errorf("a line says aigw starts without the clients, though it stops:\n%s", logs)
	}
}
