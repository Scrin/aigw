package telemetry

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/Scrin/aigw/internal/observe"
)

// batcher queues items and exports them in batches: when a batch fills, when the schedule delay passes, and on flush
// or shutdown. It's aigw's own rather than the SDK's batch processors because those count what they drop without
// telling anyone; this one reports drops and its queue's length.
type batcher[T any] struct {
	signal  string
	cfg     Batch
	export  func(context.Context, []T) error
	obs     observe.Telemetry
	queue   chan T
	flushes chan chan struct{}
	stop    chan struct{}
	done    chan struct{}
	stopped atomic.Bool
	once    sync.Once
}

func newBatcher[T any](signal string, cfg Batch, export func(context.Context, []T) error, obs observe.Telemetry) *batcher[T] {
	b := &batcher[T]{
		signal: signal, cfg: cfg, export: export, obs: obs,
		queue: make(chan T, cfg.MaxQueueSize), flushes: make(chan chan struct{}), stop: make(chan struct{}), done: make(chan struct{}),
	}
	obs.TelemetryQueue(signal, 0)
	go b.run()
	return b
}

// add queues an item, or drops it when the queue is full or the batcher has stopped.
func (b *batcher[T]) add(item T) {
	if b.stopped.Load() {
		b.obs.TelemetryDropped(b.signal, 1)
		return
	}
	select {
	case b.queue <- item:
	default:
		b.obs.TelemetryDropped(b.signal, 1)
	}
}

func (b *batcher[T]) run() {
	defer close(b.done)
	timer := time.NewTimer(b.cfg.ScheduleDelay)
	defer timer.Stop()
	batch := make([]T, 0, b.cfg.MaxExportBatchSize)
	send := func() {
		if len(batch) == 0 {
			return
		}
		b.exportBatch(batch)
		batch = make([]T, 0, b.cfg.MaxExportBatchSize)
	}
	drain := func() {
		for {
			select {
			case item := <-b.queue:
				batch = append(batch, item)
				if len(batch) >= b.cfg.MaxExportBatchSize {
					send()
				}
			default:
				send()
				return
			}
		}
	}
	for {
		select {
		case item := <-b.queue:
			batch = append(batch, item)
			if len(batch) >= b.cfg.MaxExportBatchSize {
				send()
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(b.cfg.ScheduleDelay)
			}
		case <-timer.C:
			send()
			timer.Reset(b.cfg.ScheduleDelay)
		case ch := <-b.flushes:
			drain()
			close(ch)
		case <-b.stop:
			drain()
			b.obs.TelemetryQueue(b.signal, 0)
			return
		}
		b.obs.TelemetryQueue(b.signal, len(b.queue)+len(batch))
	}
}

func (b *batcher[T]) exportBatch(items []T) {
	ctx, cancel := context.WithTimeout(context.Background(), b.cfg.ExportTimeout)
	defer cancel()
	_ = b.export(ctx, items)
}

// forceFlush exports everything queued so far.
func (b *batcher[T]) forceFlush(ctx context.Context) error {
	if b.stopped.Load() {
		return nil
	}
	ch := make(chan struct{})
	select {
	case b.flushes <- ch:
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// shutdown exports what's queued and stops.
func (b *batcher[T]) shutdown(ctx context.Context) error {
	b.once.Do(func() {
		b.stopped.Store(true)
		close(b.stop)
	})
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// exportFunc wraps an exporter's export call with the export metrics, and logs failures at most once a minute.
func exportFunc[T any](signal string, export func(context.Context, []T) error, obs observe.Telemetry, log *slog.Logger) func(context.Context, []T) error {
	var last atomic.Int64
	return func(ctx context.Context, items []T) error {
		start := time.Now()
		err := export(ctx, items)
		outcome := "ok"
		if err != nil {
			outcome = "error"
			if now := time.Now().Unix(); now-last.Load() >= 60 {
				last.Store(now)
				log.WarnContext(ctx, "telemetry export failed", "signal", signal, "items", len(items), "err", err)
			}
		}
		obs.TelemetryExport(signal, outcome, len(items), time.Since(start))
		return err
	}
}

// spanProcessor batches sampled spans for a span exporter.
type spanProcessor struct {
	b   *batcher[sdktrace.ReadOnlySpan]
	exp sdktrace.SpanExporter
}

func newSpanProcessor(exp sdktrace.SpanExporter, cfg Batch, obs observe.Telemetry, log *slog.Logger) *spanProcessor {
	return &spanProcessor{b: newBatcher("traces", cfg, exportFunc("traces", exp.ExportSpans, obs, log), obs), exp: exp}
}

func (p *spanProcessor) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (p *spanProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	if s.SpanContext().IsSampled() {
		p.b.add(s)
	}
}

func (p *spanProcessor) ForceFlush(ctx context.Context) error { return p.b.forceFlush(ctx) }

func (p *spanProcessor) Shutdown(ctx context.Context) error {
	if err := p.b.shutdown(ctx); err != nil {
		return err
	}
	return p.exp.Shutdown(ctx)
}

// logProcessor batches log records for a log exporter.
type logProcessor struct {
	b   *batcher[sdklog.Record]
	exp sdklog.Exporter
}

func newLogProcessor(exp sdklog.Exporter, cfg Batch, obs observe.Telemetry, log *slog.Logger) *logProcessor {
	return &logProcessor{b: newBatcher("logs", cfg, exportFunc("logs", exp.Export, obs, log), obs), exp: exp}
}

func (p *logProcessor) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }

func (p *logProcessor) OnEmit(_ context.Context, r *sdklog.Record) error {
	p.b.add(r.Clone())
	return nil
}

func (p *logProcessor) ForceFlush(ctx context.Context) error {
	if err := p.b.forceFlush(ctx); err != nil {
		return err
	}
	return p.exp.ForceFlush(ctx)
}

func (p *logProcessor) Shutdown(ctx context.Context) error {
	if err := p.b.shutdown(ctx); err != nil {
		return err
	}
	return p.exp.Shutdown(ctx)
}
