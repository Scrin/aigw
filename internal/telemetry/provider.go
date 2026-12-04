package telemetry

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otellog "go.opentelemetry.io/otel/log"
	lognoop "go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/version"
)

// ScopeName is the instrumentation scope aigw's spans and events carry.
const ScopeName = "github.com/Scrin/aigw"

// Provider is the running telemetry. Its tracer is always real, so every request gets a trace ID for its response
// headers; with traces off, its sampler records nothing.
type Provider struct {
	Settings   *Settings
	Tracer     trace.Tracer
	Propagator propagation.TextMapPropagator
	// Events emits GenAI events; it records nothing with log export off.
	Events otellog.Logger
	// AppLogs, when set, is the slog handler that sends aigw's own log lines over OTLP.
	AppLogs slog.Handler

	tp *sdktrace.TracerProvider
	lp *sdklog.LoggerProvider
}

// Setup starts the telemetry with s. Shut the provider down to send what's still queued.
func Setup(ctx context.Context, s *Settings, obs observe.Telemetry, log *slog.Logger) (*Provider, error) {
	if obs == nil {
		obs = observe.Nop{}
	}
	log = logging.Or(log)
	res, err := newResource(ctx, s.Resource)
	if err != nil {
		return nil, err
	}
	p := &Provider{Settings: s, Propagator: newPropagator(s.Propagators)}

	topts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res), sdktrace.WithRawSpanLimits(spanLimits())}
	if s.TracesEnabled {
		exp, err := newSpanExporter(ctx, s.Traces)
		if err != nil {
			return nil, fmt.Errorf("the trace exporter: %w", err)
		}
		topts = append(topts, sdktrace.WithSampler(observingSampler{inner: newSampler(s.Sampler, s.Ratio), obs: obs}),
			sdktrace.WithSpanProcessor(newSpanProcessor(exp, s.TraceBatch, obs, log)))
	} else {
		topts = append(topts, sdktrace.WithSampler(sdktrace.NeverSample()))
	}
	p.tp = sdktrace.NewTracerProvider(topts...)
	p.Tracer = p.tp.Tracer(ScopeName, trace.WithInstrumentationVersion(version.Version))

	if s.LogsEnabled {
		exp, err := newLogExporter(ctx, s.Logs)
		if err != nil {
			return nil, fmt.Errorf("the log exporter: %w", err)
		}
		p.lp = sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(newLogProcessor(exp, s.LogBatch, obs, log)))
		p.Events = p.lp.Logger(ScopeName, otellog.WithInstrumentationVersion(version.Version))
		if s.AppLogs {
			p.AppLogs = NewSlogHandler(p.lp.Logger(ScopeName+"/logs", otellog.WithInstrumentationVersion(version.Version)))
		}
	} else {
		p.Events = lognoop.NewLoggerProvider().Logger(ScopeName)
	}
	// Export failures are counted and logged by the exporters' wrappers; the SDK's own reports would repeat them.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { log.Debug("telemetry", "err", err) }))
	otel.SetTracerProvider(p.tp)
	otel.SetTextMapPropagator(p.Propagator)
	return p, nil
}

// Shutdown sends what's still queued and stops.
func (p *Provider) Shutdown(ctx context.Context) error {
	if p == nil {
		return nil
	}
	var errs []error
	if p.tp != nil {
		errs = append(errs, p.tp.Shutdown(ctx))
	}
	if p.lp != nil {
		errs = append(errs, p.lp.Shutdown(ctx))
	}
	return errors.Join(errs...)
}

// spanLimits drop the SDK's cap on an attribute's length: content capture has its own cap, and the backend decides
// what it keeps.
func spanLimits() sdktrace.SpanLimits {
	l := sdktrace.NewSpanLimits()
	l.AttributeValueLengthLimit = -1
	l.AttributeCountLimit = 256
	return l
}

func newPropagator(names []string) propagation.TextMapPropagator {
	var ps []propagation.TextMapPropagator
	for _, n := range names {
		switch n {
		case "tracecontext":
			ps = append(ps, propagation.TraceContext{})
		case "baggage":
			ps = append(ps, propagation.Baggage{})
		}
	}
	return propagation.NewCompositeTextMapPropagator(ps...)
}

func newResource(ctx context.Context, attrs map[string]string) (*resource.Resource, error) {
	kvs := []attribute.KeyValue{
		attribute.String("service.version", version.Version),
		attribute.String("service.instance.id", instanceID()),
	}
	for k, v := range attrs {
		kvs = append(kvs, attribute.String(k, v))
	}
	res, err := resource.New(ctx, resource.WithTelemetrySDK(), resource.WithAttributes(kvs...))
	if err != nil && !errors.Is(err, resource.ErrPartialResource) {
		return nil, fmt.Errorf("telemetry resource: %w", err)
	}
	return res, nil
}

// instanceID is a random UUID for this process, as service.instance.id asks.
func instanceID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// newSampler builds the operator's sampler. The default, traceidratio, decides by trace ID whatever a client's
// sampled flag says; the parentbased_* types follow a caller's decision.
func newSampler(typ string, ratio float64) sdktrace.Sampler {
	switch typ {
	case "always_on":
		return sdktrace.AlwaysSample()
	case "always_off":
		return sdktrace.NeverSample()
	case "parentbased_always_on":
		return sdktrace.ParentBased(sdktrace.AlwaysSample())
	case "parentbased_always_off":
		return sdktrace.ParentBased(sdktrace.NeverSample())
	case "parentbased_traceidratio":
		return sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))
	default:
		return sdktrace.TraceIDRatioBased(ratio)
	}
}

// observingSampler counts the decisions on spans that start or join a trace: those without a parent, or whose parent
// came from a client. Spans under one of aigw's own aren't counted, as they follow it.
type observingSampler struct {
	inner sdktrace.Sampler
	obs   observe.Telemetry
}

func (s observingSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	r := s.inner.ShouldSample(p)
	parent := trace.SpanContextFromContext(p.ParentContext)
	var kind string
	switch {
	case !parent.IsValid():
		kind = "none"
	case !parent.IsRemote():
		return r
	case parent.IsSampled():
		kind = "sampled"
	default:
		kind = "not_sampled"
	}
	decision := "drop"
	if r.Decision == sdktrace.RecordAndSample {
		decision = "record"
	}
	s.obs.TraceSampled(decision, kind)
	return r
}

func (s observingSampler) Description() string { return "aigw{" + s.inner.Description() + "}" }

// TraceHeaders returns the traceresponse and X-Trace-Id values for a span: the trace context it would propagate, and
// its bare trace ID. Both are "" for an invalid span.
func TraceHeaders(sc trace.SpanContext) (traceresponse, traceID string) {
	if !sc.IsValid() {
		return "", ""
	}
	flags := "00"
	if sc.IsSampled() {
		flags = "01"
	}
	return "00-" + sc.TraceID().String() + "-" + sc.SpanID().String() + "-" + flags, sc.TraceID().String()
}
