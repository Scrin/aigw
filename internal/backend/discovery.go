package backend

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
)

// maxModelList bounds a model list's size, so a broken backend can't make aigw read without end.
const maxModelList = 16 << 20

// DiscoveryObserver is what discovery reports to.
type DiscoveryObserver interface {
	observe.Discovery
	observe.Upstream
}

// Discoverer polls each backend's model list on its interval and keeps the registry current.
type Discoverer struct {
	Backends []*Backend
	Registry *Registry
	Modules  *api.Registry
	Clock    clock.Clock
	Observer DiscoveryObserver
	// Tracer traces polls; nil when telemetry.traces.discovery is off.
	Tracer     trace.Tracer
	Propagator propagation.TextMapPropagator
	Log        *slog.Logger
	// OnChange is called after a poll changes a backend's readiness.
	OnChange func()
	// OnPoll is called after every poll has published its result, with the poll's context. It returns how many of the
	// alias targets on the backend don't route, and whether any alias targets it, for the poll's span.
	OnPoll func(ctx context.Context, backend string) (aliasTargetsMissing int, watched bool)

	once sync.Once
}

// Run polls every discovered backend until ctx is done: one poll at once, then one each interval.
func (d *Discoverer) Run(ctx context.Context) {
	d.defaults()
	var wg sync.WaitGroup
	for _, b := range d.Backends {
		st, _ := d.Registry.Get(b.Name)
		if st.Static {
			d.Observer.BackendState(b.Name, true, true, len(st.List), time.Time{})
			continue
		}
		wg.Go(func() {
			for {
				d.Poll(ctx, b)
				if err := d.Clock.Sleep(ctx, b.Settings.DiscoveryInterval); err != nil {
					return
				}
			}
		})
	}
	wg.Wait()
}

// defaults fills what the caller left unset, once: Run's goroutines and direct Poll calls all get here.
func (d *Discoverer) defaults() { d.once.Do(d.setDefaults) }

func (d *Discoverer) setDefaults() {
	if d.Tracer == nil {
		d.Tracer = noop.NewTracerProvider().Tracer("")
	}
	if d.Propagator == nil {
		d.Propagator = propagation.NewCompositeTextMapPropagator()
	}
	if d.Clock == nil {
		d.Clock = clock.Real{}
	}
	d.Log = logging.Or(d.Log)
}

// api is the API a backend is polled through: the first it speaks that aigw has a module for.
func (d *Discoverer) api(b *Backend) (string, api.Outbound) {
	for _, name := range b.APIs() {
		if m, ok := d.Modules.Module(name); ok {
			return name, m.Outbound()
		}
	}
	return "", nil
}

// Poll fetches one backend's model list and publishes it.
func (d *Discoverer) Poll(ctx context.Context, b *Backend) {
	d.defaults()
	start := d.Clock.Now()
	ctx, span := d.Tracer.Start(ctx, "discover", trace.WithNewRoot(), trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attribute.String("aigw.backend", b.Name)))
	defer span.End()
	models, outcome, err := d.fetch(ctx, b)
	elapsed := d.Clock.Now().Sub(start)
	d.Observer.DiscoveryPoll(b.Name, outcome, elapsed)
	ok := err == nil
	if ok {
		models = Filter(models, b.Settings.Include, b.Settings.Exclude)
	} else {
		span.SetStatus(codes.Error, err.Error())
	}
	span.SetAttributes(attribute.String("aigw.discovery.outcome", outcome), attribute.Int("aigw.discovery.models", len(models)))
	st, ch := d.Registry.Update(b.Name, models, ok, d.Clock.Now())
	if ch.Added > 0 {
		d.Observer.DiscoveryModelChange(b.Name, "added", ch.Added)
		for _, m := range st.List {
			if _, priced := b.Settings.PriceFor(m.ID); priced {
				d.Observer.ModelPriced(b.Name, m.ID)
			}
		}
	}
	if ch.Removed > 0 {
		d.Observer.DiscoveryModelChange(b.Name, "removed", ch.Removed)
	}
	d.Observer.BackendState(b.Name, st.Ready, st.Up, len(st.List), st.LastSuccess)
	if d.OnPoll != nil {
		if missing, watched := d.OnPoll(ctx, b.Name); watched {
			span.SetAttributes(attribute.Int("aigw.discovery.alias_targets_missing", missing))
		}
	}
	switch {
	case ch.BecameReady:
		d.Log.Log(ctx, logging.LevelNotice, "backend ready", "backend", b.Name, "models", len(st.List))
	case ch.CameBack:
		d.Log.Log(ctx, logging.LevelNotice, "backend up", "backend", b.Name, "models", len(st.List))
	case ch.WentDown:
		d.Log.WarnContext(ctx, "backend down", "backend", b.Name, "outcome", outcome, "err", err, "models_kept", len(st.List))
	case !ok:
		d.Log.DebugContext(ctx, "discovery poll failed", "backend", b.Name, "outcome", outcome, "err", err)
	default:
		d.Log.DebugContext(ctx, "discovery poll", "backend", b.Name, "models", len(st.List), "added", ch.Added, "removed", ch.Removed, "duration", elapsed)
	}
	if (ch.BecameReady || ch.WentDown || ch.CameBack) && d.OnChange != nil {
		d.OnChange()
	}
}

func (d *Discoverer) fetch(ctx context.Context, b *Backend) ([]api.ModelInfo, string, error) {
	apiName, out := d.api(b)
	if out == nil {
		return nil, "bad_status", fmt.Errorf("aigw has no module for any API backend %s speaks", b.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, b.Settings.Timeout)
	defer cancel()
	target := b.URL(apiName, out.ModelsPath())
	host, port := b.ServerAddress(apiName)
	ctx, span := d.Tracer.Start(ctx, http.MethodGet, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("http.request.method", http.MethodGet), attribute.String("url.full", target),
		attribute.String("server.address", host), attribute.Int("server.port", port)))
	defer span.End()
	req, err := b.NewRequest(ctx, http.MethodGet, target, nil, http.Header{"Accept": {"application/json"}})
	if err != nil {
		return nil, "bad_status", err
	}
	d.Propagator.Inject(ctx, propagation.HeaderCarrier(req.Header))
	start := time.Now()
	resp, err := b.Do(req)
	if err != nil {
		class := ErrorClass(ctx, err)
		d.Observer.HTTPClientRequest(b.Name, host, 0, class, time.Since(start))
		span.SetAttributes(attribute.String("error.type", class))
		span.SetStatus(codes.Error, err.Error())
		outcome := class
		if class != "timeout" {
			outcome = "connect_error"
		}
		return nil, outcome, err
	}
	defer resp.Body.Close()
	errType := ""
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		errType = fmt.Sprint(resp.StatusCode)
	}
	d.Observer.HTTPClientRequest(b.Name, host, resp.StatusCode, errType, time.Since(start))
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	// The status is checked before the body is read: a 1xx answer's body is the raw connection, which no timeout covers.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		span.SetAttributes(attribute.String("error.type", errType))
		span.SetStatus(codes.Error, resp.Status)
		return nil, "bad_status", fmt.Errorf("%s answered %s", target, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelList))
	if err != nil {
		if ErrorClass(ctx, err) == "timeout" {
			return nil, "timeout", err
		}
		return nil, "bad_body", err
	}
	models, err := out.ParseModels(body)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return nil, "bad_body", err
	}
	return models, "ok", nil
}

// Filter keeps the models that match an include pattern (all, when there are none) and no exclude pattern.
func Filter(models []api.ModelInfo, include, exclude []string) []api.ModelInfo {
	out := make([]api.ModelInfo, 0, len(models))
	for _, m := range models {
		if config.Listed(include, exclude, m.ID) {
			out = append(out, m)
		}
	}
	return out
}
