package telemetry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

const minimal = `
clients: [{ name: c, bearer_token_hashes: ["sha256:3b1f0000000000000000000000000000000000000000000000000000000000aa"] }]
metrics: { auth: none }
backends: [{ name: b, apis: { openai: { base_url: "http://b.example.com/v1" } } }]
`

func parse(t *testing.T, extra string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(minimal + extra))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func envOf(vars map[string]string) config.Env {
	return config.Env{
		Getenv:   func(k string) string { return vars[k] },
		ReadFile: func(p string) ([]byte, error) { return []byte(vars["file:"+p]), nil },
	}
}

func line(s *Settings, key string) Line {
	for _, l := range s.Lines {
		if l.Key == key {
			return l
		}
	}
	return Line{}
}

func TestOffWithoutAnEndpoint(t *testing.T) {
	s, err := Resolve(parse(t, ""), envOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	if s.TracesEnabled || s.LogsEnabled || s.CaptureContent != config.NoContent || s.Sampler != "traceidratio" || s.Ratio != 1 {
		t.Errorf("%+v", s)
	}
	if got := strings.Join(s.Propagators, ","); got != "tracecontext,baggage" {
		t.Error(got)
	}
	if s.Resource["service.name"] != "aigw" {
		t.Error(s.Resource)
	}
}

func TestEnvFillsWhatTheConfigLeaves(t *testing.T) {
	s, err := Resolve(parse(t, ""), envOf(map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT":                "http://collector.example.com:4318",
		"OTEL_EXPORTER_OTLP_HEADERS":                 "authorization=Bearer%20x,tenant=t",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS":          "tenant=traces",
		"OTEL_EXPORTER_OTLP_TIMEOUT":                 "2500",
		"OTEL_TRACES_SAMPLER":                        "parentbased_traceidratio",
		"OTEL_TRACES_SAMPLER_ARG":                    "0.25",
		"OTEL_SERVICE_NAME":                          "gw",
		"OTEL_RESOURCE_ATTRIBUTES":                   "deployment.environment.name=test",
		"OTEL_LOGS_EXPORTER":                         "otlp",
		"OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT": "span_only",
		"OTEL_BSP_MAX_QUEUE_SIZE":                    "100",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !s.TracesEnabled || s.Traces.URL != "http://collector.example.com:4318/v1/traces" || s.Logs.URL != "http://collector.example.com:4318/v1/logs" {
		t.Errorf("endpoints: %+v %+v", s.Traces, s.Logs)
	}
	if s.Traces.Headers["authorization"] != "Bearer x" || s.Traces.Headers["tenant"] != "traces" || s.Logs.Headers["tenant"] != "t" {
		t.Errorf("headers: %v %v", s.Traces.Headers, s.Logs.Headers)
	}
	if s.Traces.Timeout != 2500*time.Millisecond || s.Sampler != "parentbased_traceidratio" || s.Ratio != 0.25 {
		t.Errorf("%+v", s)
	}
	if s.Resource["service.name"] != "gw" || s.Resource["deployment.environment.name"] != "test" || !s.LogsEnabled {
		t.Errorf("%+v", s)
	}
	if s.CaptureContent != config.SpanOnly || s.TraceBatch.MaxQueueSize != 100 || s.TraceBatch.MaxExportBatchSize != 100 {
		t.Errorf("%+v", s)
	}
	if l := line(s, "telemetry.traces.otlp.endpoint"); l.Source != "env (OTEL_EXPORTER_OTLP_ENDPOINT)" {
		t.Errorf("source: %+v", l)
	}
	if l := line(s, "telemetry.traces.otlp.headers"); strings.Contains(l.Value, "Bearer") {
		t.Errorf("secret not masked: %+v", l)
	}
}

func TestConfigWins(t *testing.T) {
	cfg := parse(t, `
telemetry:
  otlp: { endpoint: "https://otel.example.com:4318", protocol: grpc, timeout: 3s }
  logs: { enabled: true, otlp: { endpoint: "https://loki.example.com/otlp", protocol: http/protobuf } }
  traces: { sampler: { type: always_on } }
  capture_content: no_content
  resource: { service.name: mine }
`)
	s, err := Resolve(cfg, envOf(map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://ignored.example.com", "OTEL_TRACES_SAMPLER": "always_off",
		"OTEL_SERVICE_NAME": "ignored", "OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT": "SPAN_AND_EVENT",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if s.Traces.URL != "https://otel.example.com:4318" || s.Traces.Protocol != config.ProtocolGRPC || s.Traces.Timeout != 3*time.Second {
		t.Errorf("traces: %+v", s.Traces)
	}
	if s.Logs.URL != "https://loki.example.com/otlp/v1/logs" || s.Logs.Protocol != config.ProtocolHTTP || s.Logs.Timeout != 3*time.Second {
		t.Errorf("logs: %+v", s.Logs)
	}
	if s.Sampler != "always_on" || s.Resource["service.name"] != "mine" || s.CaptureContent != config.NoContent {
		t.Errorf("%+v", s)
	}
}

func TestDisabledAndErrors(t *testing.T) {
	s, err := Resolve(parse(t, "telemetry: { otlp: { endpoint: 'http://c.example.com' } }\n"), envOf(map[string]string{"OTEL_SDK_DISABLED": "true"}))
	if err != nil || s.TracesEnabled {
		t.Errorf("SDK disabled: %+v %v", s, err)
	}
	_, err = Resolve(parse(t, "telemetry: { traces: { enabled: true } }\n"), envOf(nil))
	if err == nil || !strings.Contains(err.Error(), "no OTLP endpoint") {
		t.Errorf("enabled without endpoint: %v", err)
	}
	_, err = Resolve(parse(t, "telemetry: { capture_content: event_only }\n"), envOf(nil))
	if err == nil || !strings.Contains(err.Error(), "needs log export") {
		t.Errorf("events without logs: %v", err)
	}
	_, err = Resolve(parse(t, ""), envOf(map[string]string{"OTEL_TRACES_EXPORTER": "zipkin"}))
	if err == nil {
		t.Error("zipkin accepted")
	}
	s, err = Resolve(parse(t, ""), envOf(map[string]string{"OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT": "lots"}))
	if err != nil || s.CaptureContent != config.NoContent || s.CaptureContentInvalid != "lots" {
		t.Errorf("invalid capture env: %+v %v", s, err)
	}
	s, err = Resolve(parse(t, ""), envOf(map[string]string{"OTEL_PROPAGATORS": "none"}))
	if err != nil || len(s.Propagators) != 0 {
		t.Errorf("propagators none: %+v %v", s.Propagators, err)
	}
}

func TestHeadersFile(t *testing.T) {
	cfg := parse(t, "telemetry: { otlp: { endpoint: 'http://c.example.com', headers_file: /h } }\n")
	s, err := Resolve(cfg, envOf(map[string]string{"file:/h": "# comment\nauthorization=Basic abc\nx-scope=1\n", "OTEL_EXPORTER_OTLP_HEADERS": "ignored=1"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Traces.Headers) != 2 || s.Traces.Headers["authorization"] != "Basic abc" {
		t.Error(s.Traces.Headers)
	}
}

type telRecorder struct {
	observe.Nop
	mu       sync.Mutex
	exports  map[string]int
	items    map[string]int
	dropped  map[string]int
	sampling []string
}

func newTelRecorder() *telRecorder {
	return &telRecorder{exports: map[string]int{}, items: map[string]int{}, dropped: map[string]int{}}
}

func (r *telRecorder) TelemetryExport(signal, outcome string, items int, _ time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.exports[signal+"/"+outcome]++
	r.items[signal] += items
}

func (r *telRecorder) TelemetryDropped(signal string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropped[signal] += n
}

func (r *telRecorder) TraceSampled(decision, parent string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sampling = append(r.sampling, decision+"/"+parent)
}

func TestBatcherDropsWhenFullAndFlushes(t *testing.T) {
	rec := newTelRecorder()
	release := make(chan struct{})
	var exported atomic.Int64
	b := newBatcher("traces", Batch{MaxQueueSize: 2, MaxExportBatchSize: 1, ScheduleDelay: time.Hour, ExportTimeout: time.Second},
		func(_ context.Context, items []int) error {
			<-release
			exported.Add(int64(len(items)))
			return nil
		}, rec)
	for i := range 10 {
		b.add(i)
	}
	close(release)
	if err := b.forceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := b.shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	dropped := rec.dropped["traces"]
	rec.mu.Unlock()
	if dropped == 0 || int(exported.Load())+dropped != 10 {
		t.Errorf("exported %d, dropped %d", exported.Load(), dropped)
	}
	b.add(99)
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.dropped["traces"] != dropped+1 {
		t.Error("an item added after shutdown wasn't counted as dropped")
	}
}

func TestSamplerOverridesAClientsDecisionByDefault(t *testing.T) {
	rec := newTelRecorder()
	s := observingSampler{inner: newSampler("traceidratio", 1), obs: rec}
	notSampled := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1}, SpanID: trace.SpanID{1}, Remote: true,
	})
	ctx := trace.ContextWithRemoteSpanContext(context.Background(), notSampled)
	r := s.ShouldSample(samplingParams(ctx))
	if r.Decision != sdktrace.RecordAndSample {
		t.Errorf("default sampler followed the client's sampled=0: %v", r.Decision)
	}
	pb := observingSampler{inner: newSampler("parentbased_always_on", 1), obs: rec}
	if r := pb.ShouldSample(samplingParams(ctx)); r.Decision == sdktrace.RecordAndSample {
		t.Error("parent-based sampler ignored the client's sampled=0")
	}
	pb.ShouldSample(samplingParams(context.Background()))
	if got := strings.Join(rec.sampling, " "); got != "record/not_sampled drop/not_sampled record/none" {
		t.Error(got)
	}
}

func TestExportEndToEnd(t *testing.T) {
	var traces, logs atomic.Int64
	var mu sync.Mutex
	var eventNames []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case TracesPath:
			traces.Add(1)
		case LogsPath:
			logs.Add(1)
			var req collogs.ExportLogsServiceRequest
			if err := proto.Unmarshal(body, &req); err == nil {
				mu.Lock()
				for _, rl := range req.GetResourceLogs() {
					for _, sl := range rl.GetScopeLogs() {
						for _, lr := range sl.GetLogRecords() {
							eventNames = append(eventNames, lr.GetEventName())
						}
					}
				}
				mu.Unlock()
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	cfg := parse(t, "telemetry: { otlp: { endpoint: '"+srv.URL+"' }, logs: { enabled: true, app_logs: true } }\n")
	s, err := Resolve(cfg, envOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	rec := newTelRecorder()
	p, err := Setup(context.Background(), s, rec, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := p.Tracer.Start(context.Background(), "test")
	tr, id := TraceHeaders(span.SpanContext())
	span.End()
	if !strings.HasPrefix(tr, "00-"+id+"-") || !strings.HasSuffix(tr, "-01") {
		t.Errorf("traceresponse %q, id %q", tr, id)
	}
	var lr otellog.Record
	lr.SetEventName("gen_ai.client.inference.exception")
	p.Events.Emit(ctx, lr)
	if p.AppLogs == nil {
		t.Fatal("app logs handler missing")
	}
	if err := p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if traces.Load() == 0 || logs.Load() == 0 {
		t.Errorf("traces %d, logs %d", traces.Load(), logs.Load())
	}
	mu.Lock()
	if len(eventNames) == 0 || eventNames[0] != "gen_ai.client.inference.exception" {
		t.Errorf("the exported log record's event name: %q", eventNames)
	}
	mu.Unlock()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.exports["traces/ok"] == 0 || rec.items["traces"] != 1 || rec.exports["logs/ok"] == 0 {
		t.Errorf("export metrics: %v %v", rec.exports, rec.items)
	}
}

func TestPropagatorRoundTrip(t *testing.T) {
	p := newPropagator([]string{"tracecontext", "baggage"})
	carrier := propagation.MapCarrier{"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-00"}
	ctx := p.Extract(context.Background(), carrier)
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() || !sc.IsRemote() || sc.IsSampled() {
		t.Errorf("%+v", sc)
	}
}

func samplingParams(ctx context.Context) sdktrace.SamplingParameters {
	return sdktrace.SamplingParameters{ParentContext: ctx, TraceID: trace.TraceID{1}, Name: "test"}
}

func TestEndpointCredentialsAndTLS(t *testing.T) {
	for name, c := range map[string]struct {
		cfg  string
		env  map[string]string
		want string
	}{
		"credentials in the config": {cfg: "telemetry: { otlp: { endpoint: 'https://user:s3cret@c.example.com' } }\n", want: "has credentials in it"},
		"credentials in a variable": {env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "https://user:s3cret@c.example.com"}, want: "has credentials in it"},
		"TLS on http":               {cfg: "telemetry: { otlp: { endpoint: 'http://c.example.com', tls: { ca_file: /etc/ca.pem } } }\n", want: "apply only to an https endpoint"},
		"OTEL TLS on http":          {env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://c.example.com", "OTEL_EXPORTER_OTLP_CERTIFICATE": "/etc/ca.pem"}, want: "apply only to an https endpoint"},
	} {
		_, err := Resolve(parse(t, c.cfg), envOf(c.env))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the password is in the error: %v", name, err)
		}
	}
	if _, err := Resolve(parse(t, "telemetry: { otlp: { endpoint: 'https://c.example.com', tls: { ca_file: /etc/ca.pem } } }\n"), envOf(nil)); err != nil {
		t.Errorf("TLS on https: %v", err)
	}
}
