package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
)

// OpenOptions are what Open needs.
type OpenOptions struct {
	Config *config.Config
	// Drivers are the drivers this build has; store.driver picks one.
	Drivers  []Driver
	Observer observe.Store
	Clock    clock.Clock
	Log      *slog.Logger
	// Tracer makes the store's spans; nil makes none.
	Tracer trace.Tracer
	// TraceBackground traces the operations no request caused, such as pings (telemetry.traces.store). Operations a
	// request caused are traced whenever the request is.
	TraceBackground bool
	// Version is aigw's version, recorded with each migration.
	Version string
	// OnChange is told when the store goes up or down, so readiness can follow at once.
	OnChange func(up bool)
}

// Handle is an open store, its health check, and the instrumentation every operation goes through.
type Handle struct {
	store  Store
	info   Info
	health *Health
	in     *instrument
}

// Open opens the configured store: it picks the driver, opens the store, takes its lock and migrates it, within
// store.timeout. Every step is counted and, with TraceBackground, traced. An error says what failed and what to change.
func Open(ctx context.Context, o OpenOptions) (*Handle, error) {
	if o.Observer == nil {
		o.Observer = observe.Nop{}
	}
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	log := logging.Or(o.Log)
	cfg := o.Config.Store
	var d Driver
	for _, dr := range o.Drivers {
		if dr.Name() == cfg.Driver {
			d = dr
		}
	}
	if d == nil {
		return nil, fmt.Errorf("store.driver: this build has no %q driver", cfg.Driver)
	}
	in := &instrument{obs: o.Observer, tracer: o.Tracer, background: o.TraceBackground, driver: d.Name(), timeout: cfg.Timeout.D()}
	octx, cancel := context.WithTimeout(ctx, cfg.Timeout.D())
	defer cancel()
	octx, span := in.span(octx, "open", true)
	start := time.Now()
	s, rep, err := d.Open(octx, Options{Config: o.Config, Version: o.Version, Clock: o.Clock, Log: log})
	took := time.Since(start)
	if err != nil {
		op := "open"
		var oe *OpError
		if errors.As(err, &oe) {
			op = oe.Op
		}
		outcome := Outcome(octx, err)
		o.Observer.StoreOperation(op, outcome, took)
		in.end(span, outcome)
		if outcome == "timeout" {
			return nil, fmt.Errorf("store: opening the %s store didn't finish within store.timeout (%s): %w", d.Name(), cfg.Timeout, err)
		}
		return nil, fmt.Errorf("store: %w", err)
	}
	for _, m := range rep.Migrations {
		o.Observer.StoreOperation("migrate", "ok", m.Took)
	}
	if rep.Backup != nil {
		o.Observer.StoreOperation("backup", "ok", rep.Backup.Took)
	}
	o.Observer.StoreOperation("open", "ok", took)
	in.end(span, "ok")
	info := s.Info()
	o.Observer.StoreOpened(info.Driver, info.SchemaVersion)
	log.Log(ctx, logging.LevelNotice, "store opened", "driver", info.Driver, "location", info.Location,
		"schema_version", info.SchemaVersion, "new", rep.Created, "migrations", len(rep.Migrations), "took", took)
	h := &Handle{store: s, info: info, in: in}
	h.health = newHealth(s, in, cfg.PingInterval.D(), cfg.PingTimeout.D(), o.Observer, o.Clock, log, o.OnChange)
	in.kick = h.health.Kick
	return h, nil
}

// Info is what the store is.
func (h *Handle) Info() Info { return h.info }

// Health is the store's health check.
func (h *Handle) Health() *Health { return h.health }

// Close closes the store. The health check must have stopped.
func (h *Handle) Close() error { return h.store.Close() }

// Live is the store's live view, every call counted, traced and bounded by store.timeout.
func (h *Handle) Live() Live { return instrumentedLive{in: h.in, l: h.store.Live()} }

// Clients is the store's clients and their audit, every call counted, traced and bounded by store.timeout.
func (h *Handle) Clients() Clients { return instrumentedClients{in: h.in, c: h.store.Clients()} }

type instrumentedClients struct {
	in *instrument
	c  Clients
}

func (i instrumentedClients) List(ctx context.Context) ([]Client, int64, error) {
	var out []Client
	var rev int64
	err := i.in.run(ctx, "clients_load", func(ctx context.Context) error {
		var err error
		out, rev, err = i.c.List(ctx)
		return err
	})
	return out, rev, err
}

func (i instrumentedClients) Revision(ctx context.Context) (int64, error) {
	var rev int64
	err := i.in.run(ctx, "clients_revision", func(ctx context.Context) error {
		var err error
		rev, err = i.c.Revision(ctx)
		return err
	})
	return rev, err
}

func (i instrumentedClients) Create(ctx context.Context, c Client, a AuditEntry) (Client, error) {
	var out Client
	err := i.in.run(ctx, "client_create", func(ctx context.Context) error {
		var err error
		out, err = i.c.Create(ctx, c, a)
		return err
	})
	return out, err
}

func (i instrumentedClients) Update(ctx context.Context, c Client, ifRevision int64, a AuditEntry) (Client, error) {
	var out Client
	err := i.in.run(ctx, "client_update", func(ctx context.Context) error {
		var err error
		out, err = i.c.Update(ctx, c, ifRevision, a)
		return err
	})
	return out, err
}

func (i instrumentedClients) Delete(ctx context.Context, name string, ifRevision int64, a AuditEntry) error {
	return i.in.run(ctx, "client_delete", func(ctx context.Context) error { return i.c.Delete(ctx, name, ifRevision, a) })
}

func (i instrumentedClients) Record(ctx context.Context, a AuditEntry) error {
	return i.in.run(ctx, "audit_record", func(ctx context.Context) error { return i.c.Record(ctx, a) })
}

func (i instrumentedClients) Audit(ctx context.Context, q AuditQuery) ([]AuditEntry, error) {
	var out []AuditEntry
	err := i.in.run(ctx, "audit_read", func(ctx context.Context) error {
		var err error
		out, err = i.c.Audit(ctx, q)
		return err
	})
	return out, err
}

func (i instrumentedClients) PruneAudit(ctx context.Context, before time.Time) (int, error) {
	var n int
	err := i.in.run(ctx, "audit_prune", func(ctx context.Context) error {
		var err error
		n, err = i.c.PruneAudit(ctx, before)
		return err
	})
	return n, err
}

// Sessions is the store's kept sessions, every call counted, traced and bounded by store.timeout.
func (h *Handle) Sessions() Sessions { return instrumentedSessions{in: h.in, s: h.store.Sessions()} }

// Spending is what the store keeps of clients' spending, every call counted, traced and bounded by store.timeout.
func (h *Handle) Spending() Spending { return instrumentedSpending{in: h.in, s: h.store.Spending()} }

type instrumentedSpending struct {
	in *instrument
	s  Spending
}

func (i instrumentedSpending) Load(ctx context.Context, from string) ([]SpendingDay, error) {
	var out []SpendingDay
	err := i.in.run(ctx, "spending_load", func(ctx context.Context) error {
		var err error
		out, err = i.s.Load(ctx, from)
		return err
	})
	return out, err
}

func (i instrumentedSpending) Save(ctx context.Context, days []SpendingDay, before string) error {
	return i.in.run(ctx, "spending_save", func(ctx context.Context) error { return i.s.Save(ctx, days, before) })
}

func (i instrumentedSpending) Clear(ctx context.Context) error {
	return i.in.run(ctx, "spending_clear", func(ctx context.Context) error { return i.s.Clear(ctx) })
}

type instrumentedLive struct {
	in *instrument
	l  Live
}

func (i instrumentedLive) Load(ctx context.Context, instance string, q LiveQuery) (LiveState, error) {
	var st LiveState
	err := i.in.run(ctx, "live_load", func(ctx context.Context) error {
		var err error
		st, err = i.l.Load(ctx, instance, q)
		return err
	})
	return st, err
}

func (i instrumentedLive) Save(ctx context.Context, instance string, b LiveBatch) error {
	return i.in.run(ctx, "live_save", func(ctx context.Context) error { return i.l.Save(ctx, instance, b) })
}

func (i instrumentedLive) Reset(ctx context.Context, instance string) error {
	return i.in.run(ctx, "live_reset", func(ctx context.Context) error { return i.l.Reset(ctx, instance) })
}

type instrumentedSessions struct {
	in *instrument
	s  Sessions
}

func (i instrumentedSessions) Put(ctx context.Context, instance string, ss []Session) error {
	return i.in.run(ctx, "sessions_save", func(ctx context.Context) error { return i.s.Put(ctx, instance, ss) })
}

func (i instrumentedSessions) Take(ctx context.Context, instance string) ([]Session, error) {
	var out []Session
	err := i.in.run(ctx, "sessions_load", func(ctx context.Context) error {
		var err error
		out, err = i.s.Take(ctx, instance)
		return err
	})
	return out, err
}

func (i instrumentedSessions) Clear(ctx context.Context) error {
	return i.in.run(ctx, "sessions_clear", func(ctx context.Context) error { return i.s.Clear(ctx) })
}

// Outcome classifies an operation's error as a value of observe.StoreOutcomes.
func Outcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrLocked):
		return "locked"
	case errors.Is(err, ErrConflict):
		return "conflict"
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timeout"
	default:
		return "error"
	}
}

// instrument counts and traces store operations, so no provider measures itself.
type instrument struct {
	obs        observe.Store
	tracer     trace.Tracer
	background bool
	driver     string
	timeout    time.Duration
	// kick asks the health check for a ping now, after an operation that may mean the store has failed.
	kick func()
}

// span starts an operation's span: always when a traced request caused it, and for background work only with
// telemetry.traces.store. It carries no SQL and no values.
func (in *instrument) span(ctx context.Context, op string, background bool) (context.Context, trace.Span) {
	if in.tracer == nil {
		return ctx, nil
	}
	if !trace.SpanFromContext(ctx).SpanContext().IsValid() && (!background || !in.background) {
		return ctx, nil
	}
	return in.tracer.Start(ctx, "store "+op, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("db.system.name", in.driver), attribute.String("db.operation.name", op)))
}

func (in *instrument) end(span trace.Span, outcome string) {
	if span == nil {
		return
	}
	if outcome != "ok" {
		span.SetAttributes(attribute.String("error.type", outcome))
		span.SetStatus(codes.Error, outcome)
	}
	span.End()
}

// run runs one operation within store.timeout, counted and traced. A failure that may mean the store itself has
// failed (an error, a timeout, a lock) asks the health check for a ping at once; a conflict or a missing record is an
// answer, not a failure.
func (in *instrument) run(ctx context.Context, op string, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, in.timeout)
	defer cancel()
	ctx, span := in.span(ctx, op, true)
	start := time.Now()
	err := f(ctx)
	outcome := Outcome(ctx, err)
	in.obs.StoreOperation(op, outcome, time.Since(start))
	in.end(span, outcome)
	switch outcome {
	case "error", "timeout", "locked":
		if in.kick != nil {
			in.kick()
		}
	}
	return err
}
