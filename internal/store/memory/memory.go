// Package memory is an in-memory store for tests: it keeps nothing past the process, so it's never offered in the
// config. As a second implementation of internal/store's interfaces from the start, it keeps them from taking SQL's
// shape, and it passes the same conformance suite as every provider.
package memory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sync"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/store"
)

// Store is one in-memory store. It outlives the opens of it, as a file does, so reopening finds what an earlier open
// left; like a file, only one open at a time may hold it.
type Store struct {
	mu       sync.Mutex
	held     bool
	version  int
	id       string
	created  time.Time
	live     map[string]*liveView
	sessions map[string][]store.Session
	clients  map[string]store.Client
	spending map[spendingKey]store.SpendingDay
	revision int64
	audit    []store.AuditEntry
}

// liveView is one instance's kept view.
type liveView struct {
	meta     store.LiveMeta
	requests map[uint64]store.LiveRecord
	groups   map[[2]string]store.LiveGroup
	slots    map[liveSlotKey]store.LiveSlot
}

type liveSlotKey struct {
	kind, name string
	at         time.Time
}

// New makes an empty store.
func New() *Store {
	return &Store{
		live: map[string]*liveView{}, sessions: map[string][]store.Session{}, clients: map[string]store.Client{},
		spending: map[spendingKey]store.SpendingDay{},
	}
}

// SetSchemaVersion makes the store look migrated to v, as by a later aigw.
func (s *Store) SetSchemaVersion(v int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = v
}

// Driver opens one in-memory store under a name of its choosing.
type Driver struct {
	Store *Store
	// As is the name the driver answers to; "memory" when it's "".
	As string
}

var _ store.Driver = Driver{}

// Name is the driver's name.
func (d Driver) Name() string {
	if d.As == "" {
		return "memory"
	}
	return d.As
}

// Open opens the store, "migrating" a new one to store.SchemaVersion.
func (d Driver) Open(_ context.Context, o store.Options) (store.Store, store.OpenReport, error) {
	var rep store.OpenReport
	s := d.Store
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held {
		return nil, rep, &store.OpError{Op: "open", Err: store.Errorf(store.ErrLocked, "this in-memory store is open already")}
	}
	if s.version > store.SchemaVersion {
		return nil, rep, fmt.Errorf("%w: it's at version %d, and this aigw knows up to %d", store.ErrSchemaNewer, s.version, store.SchemaVersion)
	}
	clk := o.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	if s.id == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		s.id, s.created, rep.Created = hex.EncodeToString(b[:]), clk.Now().UTC(), true
	}
	for v := s.version + 1; v <= store.SchemaVersion; v++ {
		rep.Migrations = append(rep.Migrations, store.Migration{Version: v})
	}
	s.version = store.SchemaVersion
	s.held = true
	return &open{s: s, name: d.Name()}, rep, nil
}

// open is one open of a Store.
type open struct {
	s      *Store
	name   string
	closed bool
}

func (o *open) Info() store.Info {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	return store.Info{Driver: o.name, SchemaVersion: o.s.version, ID: o.s.id, Created: o.s.created, Location: "memory"}
}

func (o *open) Ping(ctx context.Context) (store.PingResult, error) {
	if err := ctx.Err(); err != nil {
		return store.PingResult{Size: -1}, err
	}
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	if o.closed {
		return store.PingResult{Size: -1}, fmt.Errorf("the in-memory store is closed")
	}
	return store.PingResult{Size: -1}, nil
}

func (o *open) Close() error {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	if !o.closed {
		o.closed, o.s.held = true, false
	}
	return nil
}
