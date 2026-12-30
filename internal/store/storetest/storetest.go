// Package storetest is the conformance suite every store provider runs, and a wrapper that makes any provider's
// store fail on demand, for the tests of what uses a store. A new provider passes Run before it's wired in.
package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
)

// Harness is what the suite needs to drive a provider.
type Harness struct {
	// New gives a driver and a config for a new, empty store. Opening the config again reopens the same store.
	New func(t *testing.T) (store.Driver, *config.Config)
	// SetSchemaVersion makes the closed store look migrated to v by a later aigw.
	SetSchemaVersion func(t *testing.T, cfg *config.Config, v int)
}

func open(t *testing.T, d store.Driver, cfg *config.Config) (store.Store, store.OpenReport, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return d.Open(ctx, store.Options{Config: cfg, Version: "test", Clock: clock.Real{}})
}

func mustOpen(t *testing.T, d store.Driver, cfg *config.Config) (store.Store, store.OpenReport) {
	t.Helper()
	s, rep, err := open(t, d, cfg)
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	return s, rep
}

// Run runs every conformance case against a provider.
func Run(t *testing.T, h Harness) {
	t.Run("open", func(t *testing.T) {
		d, cfg := h.New(t)
		s, rep := mustOpen(t, d, cfg)
		defer s.Close()
		if !rep.Created {
			t.Error("a new store isn't reported as created")
		}
		if len(rep.Migrations) != store.SchemaVersion {
			t.Errorf("a new store applied %d migrations, want %d", len(rep.Migrations), store.SchemaVersion)
		}
		in := s.Info()
		if in.Driver != d.Name() {
			t.Errorf("Info().Driver %q, want %q", in.Driver, d.Name())
		}
		if in.SchemaVersion != store.SchemaVersion {
			t.Errorf("schema version %d, want %d: every provider reaches the same version", in.SchemaVersion, store.SchemaVersion)
		}
		if in.ID == "" || in.Created.IsZero() {
			t.Errorf("a store needs an ID and a creation time: %+v", in)
		}
		if _, err := s.Ping(context.Background()); err != nil {
			t.Errorf("ping: %v", err)
		}
	})
	t.Run("reopen", func(t *testing.T) {
		d, cfg := h.New(t)
		s, _ := mustOpen(t, d, cfg)
		first := s.Info()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s, rep := mustOpen(t, d, cfg)
		defer s.Close()
		if rep.Created || len(rep.Migrations) != 0 || rep.Backup != nil {
			t.Errorf("reopening an up-to-date store: %+v, want nothing created, migrated or copied", rep)
		}
		if got := s.Info(); got.ID != first.ID || !got.Created.Equal(first.Created) {
			t.Errorf("reopened as %+v, was %+v", got, first)
		}
	})
	t.Run("locked", func(t *testing.T) {
		d, cfg := h.New(t)
		s, _ := mustOpen(t, d, cfg)
		defer s.Close()
		if s2, _, err := open(t, d, cfg); err == nil {
			_ = s2.Close()
			t.Fatal("a second open of a held store succeeded")
		} else if !errors.Is(err, store.ErrLocked) {
			t.Errorf("a second open: %v, want ErrLocked", err)
		}
	})
	t.Run("released", func(t *testing.T) {
		d, cfg := h.New(t)
		s, _ := mustOpen(t, d, cfg)
		_ = s.Close()
		s, _ = mustOpen(t, d, cfg)
		_ = s.Close()
	})
	t.Run("live", func(t *testing.T) { runLive(t, h) })
	t.Run("sessions", func(t *testing.T) { runSessions(t, h) })
	t.Run("clients", func(t *testing.T) { runClients(t, h) })
	t.Run("spending", func(t *testing.T) { runSpending(t, h) })
	t.Run("newer schema", func(t *testing.T) {
		d, cfg := h.New(t)
		s, _ := mustOpen(t, d, cfg)
		_ = s.Close()
		h.SetSchemaVersion(t, cfg, store.SchemaVersion+1)
		if s, _, err := open(t, d, cfg); err == nil {
			_ = s.Close()
			t.Fatal("a store at a newer schema opened")
		} else if !errors.Is(err, store.ErrSchemaNewer) {
			t.Errorf("a newer schema: %v, want ErrSchemaNewer", err)
		}
	})
}

// Faulty wraps a driver so a test can make its store fail: pings that fail or hang, or an open that fails.
type Faulty struct {
	Driver store.Driver

	mu       sync.Mutex
	pingErr  error
	hang     chan struct{}
	openErr  error
	saveErr  error
	writeErr error
	loadErr  error
	// spendErr and spendLoadErr fail the saves and loads of spending.
	spendErr, spendLoadErr error
}

var _ store.Driver = (*Faulty)(nil)

// Name is the wrapped driver's.
func (f *Faulty) Name() string { return f.Driver.Name() }

// FailOpen makes opens fail with err; nil lets them through.
func (f *Faulty) FailOpen(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openErr = err
}

// FailPings makes pings fail with err; nil lets them through.
func (f *Faulty) FailPings(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pingErr = err
}

// FailLiveSaves makes the live view's saves fail with err; nil lets them through.
func (f *Faulty) FailLiveSaves(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveErr = err
}

// FailClientWrites makes writes of clients and the audit (create, update, delete, record) fail with err; nil lets
// them through.
func (f *Faulty) FailClientWrites(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writeErr = err
}

// FailClientLoads makes reading the clients (list) fail with err, while the store otherwise works; nil lets it through.
func (f *Faulty) FailClientLoads(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loadErr = err
}

// FailSpendingSaves makes saves of clients' spending fail with err; nil lets them through.
func (f *Faulty) FailSpendingSaves(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spendErr = err
}

// FailSpendingLoads makes reading clients' spending fail with err, while the store otherwise works; nil lets it
// through.
func (f *Faulty) FailSpendingLoads(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.spendLoadErr = err
}

// HangPings makes pings block, past their context, until release is called.
func (f *Faulty) HangPings() (release func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan struct{})
	f.hang = ch
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			if f.hang == ch {
				f.hang = nil
			}
			f.mu.Unlock()
			close(ch)
		})
	}
}

// Open opens the wrapped driver's store, unless opens are made to fail.
func (f *Faulty) Open(ctx context.Context, o store.Options) (store.Store, store.OpenReport, error) {
	f.mu.Lock()
	err := f.openErr
	f.mu.Unlock()
	if err != nil {
		return nil, store.OpenReport{}, err
	}
	s, rep, err := f.Driver.Open(ctx, o)
	if err != nil {
		return nil, rep, err
	}
	return &faultyStore{Store: s, f: f}, rep, nil
}

type faultyStore struct {
	store.Store
	f *Faulty
}

func (s *faultyStore) Ping(ctx context.Context) (store.PingResult, error) {
	s.f.mu.Lock()
	err, hang := s.f.pingErr, s.f.hang
	s.f.mu.Unlock()
	if hang != nil {
		<-hang
	}
	if err != nil {
		return store.PingResult{Size: -1}, err
	}
	return s.Store.Ping(ctx)
}

func (s *faultyStore) Live() store.Live { return faultyLive{Live: s.Store.Live(), f: s.f} }

func (s *faultyStore) Clients() store.Clients {
	return faultyClients{Clients: s.Store.Clients(), f: s.f}
}

func (s *faultyStore) Spending() store.Spending {
	return faultySpending{Spending: s.Store.Spending(), f: s.f}
}

type faultySpending struct {
	store.Spending
	f *Faulty
}

func (s faultySpending) Load(ctx context.Context, from string) ([]store.SpendingDay, error) {
	s.f.mu.Lock()
	err := s.f.spendLoadErr
	s.f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.Spending.Load(ctx, from)
}

func (s faultySpending) Save(ctx context.Context, days []store.SpendingDay, before string) error {
	s.f.mu.Lock()
	err := s.f.spendErr
	s.f.mu.Unlock()
	if err != nil {
		return err
	}
	return s.Spending.Save(ctx, days, before)
}

type faultyClients struct {
	store.Clients
	f *Faulty
}

func (c faultyClients) err() error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	return c.f.writeErr
}

func (c faultyClients) List(ctx context.Context) ([]store.Client, int64, error) {
	c.f.mu.Lock()
	err := c.f.loadErr
	c.f.mu.Unlock()
	if err != nil {
		return nil, 0, err
	}
	return c.Clients.List(ctx)
}

func (c faultyClients) Create(ctx context.Context, cl store.Client, a store.AuditEntry) (store.Client, error) {
	if err := c.err(); err != nil {
		return cl, err
	}
	return c.Clients.Create(ctx, cl, a)
}

func (c faultyClients) Update(ctx context.Context, cl store.Client, rev int64, a store.AuditEntry) (store.Client, error) {
	if err := c.err(); err != nil {
		return cl, err
	}
	return c.Clients.Update(ctx, cl, rev, a)
}

func (c faultyClients) Delete(ctx context.Context, name string, rev int64, a store.AuditEntry) error {
	if err := c.err(); err != nil {
		return err
	}
	return c.Clients.Delete(ctx, name, rev, a)
}

func (c faultyClients) Record(ctx context.Context, a store.AuditEntry) error {
	if err := c.err(); err != nil {
		return err
	}
	return c.Clients.Record(ctx, a)
}

type faultyLive struct {
	store.Live
	f *Faulty
}

func (l faultyLive) Save(ctx context.Context, instance string, b store.LiveBatch) error {
	l.f.mu.Lock()
	err := l.f.saveErr
	l.f.mu.Unlock()
	if err != nil {
		return err
	}
	return l.Live.Save(ctx, instance, b)
}
