// Package store is where aigw keeps state across restarts, when it has a store: the interfaces every provider
// implements, the record types they keep, opening a store through its driver, and watching its health. Consumers use
// these interfaces and never see SQL; a provider is a package that implements them and passes internal/store/storetest.
//
// A configured store is part of what aigw needs to run. aigw doesn't start without it, and while it's down aigw
// refuses everything but the web UI and fails its probes, because the store may hold configuration that stops
// something from happening.
package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
)

// SchemaVersion is the schema this aigw knows. Every provider's migrations reach it, and a store at a newer version
// is refused: going back means restoring the copy taken before the migration.
const SchemaVersion = 5

// The errors a provider reports, which callers tell apart with errors.Is.
var (
	// ErrLocked is a store another aigw holds.
	ErrLocked = errors.New("the store is in use by another aigw")
	// ErrSchemaNewer is a store a later aigw migrated.
	ErrSchemaNewer = errors.New("the store's schema is newer than this aigw knows")
	// ErrNotFound is something the store doesn't hold.
	ErrNotFound = errors.New("not found in the store")
	// ErrConflict is a change that conflicts with what the store holds.
	ErrConflict = errors.New("conflicts with what the store holds")
)

// Errorf is an error of a kind (ErrLocked, …) with a message of its own: errors.Is finds the kind, and the message says
// what happened and what to do without repeating the kind's words.
func Errorf(kind error, format string, args ...any) error {
	return &kindError{kind: kind, msg: fmt.Sprintf(format, args...)}
}

type kindError struct {
	kind error
	msg  string
}

func (e *kindError) Error() string        { return e.msg }
func (e *kindError) Is(target error) bool { return target == e.kind }

// OpError is a failure in one step of opening a store (open, migrate or backup), so it's counted under that step.
type OpError struct {
	Op  string
	Err error
}

func (e *OpError) Error() string { return e.Err.Error() }
func (e *OpError) Unwrap() error { return e.Err }

// Driver opens one kind of store. cmd/aigw lists the drivers, as it lists API modules.
type Driver interface {
	// Name is the driver as store.driver names it.
	Name() string
	// Open opens the store, takes its lock and applies its migrations. It fails with ErrLocked when another aigw
	// holds the store, and ErrSchemaNewer when its schema is newer than SchemaVersion.
	Open(ctx context.Context, o Options) (Store, OpenReport, error)
}

// Options are what a driver needs to open its store.
type Options struct {
	// Config holds the driver's own block (store.sqlite, …).
	Config *config.Config
	// Version is aigw's version, recorded with each migration it applies.
	Version string
	Clock   clock.Clock
	Log     *slog.Logger
}

// OpenReport is what opening did besides opening: the migrations applied and the copy taken before them.
type OpenReport struct {
	// Created is set when the store was new.
	Created    bool
	Migrations []Migration
	// Backup is the copy taken before migrating, or nil when there was nothing to copy.
	Backup *Backup
}

// Migration is one migration applied.
type Migration struct {
	Version int
	Took    time.Duration
}

// Backup is a copy of the store taken before migrating it.
type Backup struct {
	Path string
	Took time.Duration
}

// Store is one open store. Every call is given a context bounded by store.timeout.
type Store interface {
	// Info is what the store is.
	Info() Info
	// Ping checks the store can commit a write, and reports its size.
	Ping(ctx context.Context) (PingResult, error)
	// Close releases the store; it's called once, last, at shutdown.
	Close() error
	// Live keeps the web UI's live view across restarts.
	Live() Live
	// Sessions keeps the web UI's sessions across a clean restart.
	Sessions() Sessions
	// Clients keeps the clients made in the web UI, and the audit of changes to them.
	Clients() Clients
	// Spending keeps what clients spent.
	Spending() Spending
}

// Spending keeps what clients spent, per day and currency, so spending limits hold across restarts.
type Spending interface {
	// Load reads every instance's days from a day on, by instance, client, day and currency.
	Load(ctx context.Context, from string) ([]SpendingDay, error)
	// Save writes days, replacing the totals kept for them, and deletes every instance's days from before a day, in one
	// transaction. Totals are absolute, so repeating a save changes nothing.
	Save(ctx context.Context, days []SpendingDay, before string) error
	// Clear deletes everything kept, of every instance.
	Clear(ctx context.Context) error
}

// SpendingDay is what one client spent in one currency on one day, as one instance counted it.
type SpendingDay struct {
	Instance, Client string
	// Day is YYYY-MM-DD, in limits.time_zone.
	Day      string
	Currency string
	Amount   float64
	// Uncounted is how many calls had a cost aigw doesn't know, which Amount leaves out.
	Uncounted int64
}

// Clients keeps the clients made in the web UI, shared by every instance on the store, and the audit of every change
// to them. The store checks what it can (unique names, token hashes and Basic usernames, revisions); validating a
// client against the config is internal/clients's.
type Clients interface {
	// List is every client, by name, and the clients' revision.
	List(ctx context.Context) ([]Client, int64, error)
	// Revision changes with every write, so another instance can tell its copy is stale.
	Revision(ctx context.Context) (int64, error)
	// Create adds a client, with its audit entry, in one transaction: ErrConflict when its name, one of its token
	// hashes or its Basic username is taken. It returns the client as kept, its revision set.
	Create(ctx context.Context, c Client, a AuditEntry) (Client, error)
	// Update replaces a client's fields and credentials if its revision is still ifRevision (ErrConflict otherwise,
	// ErrNotFound without the client), with its audit entry, in one transaction.
	Update(ctx context.Context, c Client, ifRevision int64, a AuditEntry) (Client, error)
	// Delete removes a client and its tokens if its revision is still ifRevision, with its audit entry.
	Delete(ctx context.Context, name string, ifRevision int64, a AuditEntry) error
	// Record writes an audit entry on its own: a change refused before it reached the store.
	Record(ctx context.Context, a AuditEntry) error
	// Audit reads entries, newest first.
	Audit(ctx context.Context, q AuditQuery) ([]AuditEntry, error)
	// PruneAudit deletes the entries from before a time, and says how many.
	PruneAudit(ctx context.Context, before time.Time) (int, error)
}

// Client is a client made in the web UI.
type Client struct {
	Name        string
	Description string
	Enabled     bool
	// Backends are the backends it may use; nil is every one.
	Backends []string
	// ModelsInclude and ModelsExclude are its model patterns (<backend>/<model> globs); nil is no list, and both nil
	// is no restriction.
	ModelsInclude, ModelsExclude []string
	// MaxRequestBody, ForwardUsage and SeesCosts override the global settings when set.
	MaxRequestBody *int64
	ForwardUsage   string
	SeesCosts      *bool
	// Spending is its spending limits; nil is no limit.
	Spending  *config.SpendingLimits
	Tokens    []Token
	Basic     *Basic
	Created   time.Time
	CreatedBy string
	Updated   time.Time
	UpdatedBy string
	// Revision is set by the store: it changes with every write to the client.
	Revision int64
}

// Token is one of a client's bearer tokens, as its hash: never the token.
type Token struct {
	ID, Hash, Label string
	Created         time.Time
	CreatedBy       string
}

// Basic is a client's Basic username and the argon2id hash of its password.
type Basic struct {
	Username, PasswordHash string
}

// AuditEntry is one change to clients, or one refused: who, from where, what, and how it went. Detail says what
// changed, as JSON; never a credential or its hash.
type AuditEntry struct {
	ID            int64
	At            time.Time
	User, Via     string
	ClientAddress string
	Action        string
	Target        string
	Result        string
	Detail        string
}

// AuditQuery is a page of the audit, newest first: at most Limit entries, before the entry with ID Before (0 for the
// newest).
type AuditQuery struct {
	Before int64
	Limit  int
}

// Live keeps the web UI's live view, per instance. Its documents are bytes that internal/live encodes and decodes:
// the store keeps them, with the columns it sorts and prunes by, and never looks inside them, so the UI's wire format
// can change without a migration.
type Live interface {
	// Load reads an instance's kept view: its meta, its newest requests, its groups and its slots, as q bounds them.
	Load(ctx context.Context, instance string, q LiveQuery) (LiveState, error)
	// Save writes one batch in one transaction: upserts, then pruning.
	Save(ctx context.Context, instance string, b LiveBatch) error
	// Reset forgets an instance's kept view.
	Reset(ctx context.Context, instance string) error
}

// LiveQuery bounds what Load reads.
type LiveQuery struct {
	// Requests is the most requests read, newest first by when they ended; only those that ended after EndedAfter.
	Requests   int
	EndedAfter time.Time
	// SlotsAfter keeps slots that start before it out.
	SlotsAfter time.Time
}

// LiveState is an instance's kept view.
type LiveState struct {
	// Found is set when the instance has a kept view; without one, the rest is empty.
	Found bool
	Meta  LiveMeta
	// Requests are oldest first.
	Requests []LiveRecord
	Groups   []LiveGroup
	Slots    []LiveSlot
	// Others are the other instances that have a kept view in the store.
	Others []string
}

// LiveMeta is an instance's view as a whole.
type LiveMeta struct {
	// Since is when its totals began; NextID the next request's ID.
	Since  time.Time
	NextID uint64
	// Resolution is the slots' length at the resolution (ui.history.resolution) when they were saved.
	Resolution time.Duration
	// SavedAt is when the batch that last wrote it was saved.
	SavedAt time.Time
}

// LiveRecord is one finished request.
type LiveRecord struct {
	ID    uint64
	Ended time.Time
	Doc   []byte
}

// LiveGroup is the totals of one group: the gateway's, a backend's, a client's, a model's or an alias's.
type LiveGroup struct {
	Kind, Name string
	Doc        []byte
}

// LiveSlot is one history slot of a group.
type LiveSlot struct {
	Kind, Name string
	At         time.Time
	Doc        []byte
}

// LiveBatch is one save: what changed since the last one, and how far to prune.
type LiveBatch struct {
	Meta     LiveMeta
	Requests []LiveRecord
	Groups   []LiveGroup
	// AllGroups says Groups are every group the instance has, so the store drops the instance's others.
	AllGroups bool
	Slots     []LiveSlot
	// KeepRequests prunes the instance's requests beyond the newest this many.
	KeepRequests int
	// SlotsBefore prunes the instance's slots that start before the time given for their kind.
	SlotsBefore map[string]time.Time
	// EndedBefore prunes every instance's requests that ended before it, so no record outlives the retention.
	EndedBefore time.Time
}

// Sessions keeps the web UI's sessions across a clean restart: put at shutdown, and taken (read and deleted at once)
// at startup, so the store holds them only while aigw is stopped. Its documents are internal/webapi's.
type Sessions interface {
	// Put replaces an instance's kept sessions.
	Put(ctx context.Context, instance string, ss []Session) error
	// Take reads an instance's kept sessions and deletes them, in one transaction.
	Take(ctx context.Context, instance string) ([]Session, error)
	// Clear deletes every instance's kept sessions.
	Clear(ctx context.Context) error
}

// Session is one kept session: the hash that identifies it, and its document.
type Session struct {
	Key string
	Doc []byte
}

// Info is what a store is.
type Info struct {
	Driver        string
	SchemaVersion int
	// ID is the store's own random ID, set when it was created; Created is when.
	ID      string
	Created time.Time
	// Location is where the store is, for logs and the web UI: a path, never a credential.
	Location string
}

// PingResult is what a ping found besides the store being there.
type PingResult struct {
	// Size is the store's size in bytes, or negative when the provider can't tell.
	Size int64
}
