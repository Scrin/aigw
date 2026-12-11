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
	in := &instrument{obs: o.Observer, tracer: o.Tracer, background: o.TraceBackground, driver: d.Name()}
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
	return h, nil
}

// Info is what the store is.
func (h *Handle) Info() Info { return h.info }

// Health is the store's health check.
func (h *Handle) Health() *Health { return h.health }

// Close closes the store. The health check must have stopped.
func (h *Handle) Close() error { return h.store.Close() }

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
