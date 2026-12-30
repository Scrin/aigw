package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/backend"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/cost"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/router"
	"github.com/Scrin/aigw/internal/sse"
)

// The causes a call's context is cancelled with, so its outcome can be told apart.
var (
	errRequestTimeout = errors.New("the request timeout ran out")
	errStreamIdle     = errors.New("the stream went idle")
	errClientGone     = errors.New("the client went away")
)

// maxErrorBody bounds how much of a backend's error response is read and passed on.
const maxErrorBody = 1 << 20

// call is one inference call: the request on its way to a backend and back.
type call struct {
	*request
	out   api.Outbound
	tr    api.Translator
	upAPI string
	be    *backend.Backend
	route router.Route
	req   *api.Request // as the client sent it
	upReq *api.Request // as the backend gets it
	mode  config.CaptureMode

	started  time.Time
	labels   observe.GenAILabels
	span     trace.Span
	spanCtx  context.Context
	observer api.Observer
	pres     api.Presenter

	attempts  int
	chunks    int
	ttfc      time.Duration
	outcome   string
	errType   string
	status    int
	streamed  bool
	upBody    []byte
	retriedOn string

	// price is the configured price for the backend's model, nil when none applies or cost tracking is off; cost is
	// the call's cost, decided in finish.
	price *config.PriceValues
	cost  cost.Decision
}

func (rq *request) inference() {
	if want := rq.ep.MediaType; want != "" {
		if got, _, err := mime.ParseMediaType(rq.r.Header.Get("Content-Type")); err != nil || got != want {
			rq.reject("unsupported_media_type", api.Errorf(api.ErrMediaType, "unsupported_media_type",
				fmt.Sprintf("send the request body as %s, with Content-Type: %s", want, want)))
			return
		}
	}
	body, tooLarge, err := rq.readBody()
	switch {
	case err != nil:
		rq.reject("bad_request", api.Errorf(api.ErrBadRequest, "unreadable_body", "the request body couldn't be read"))
		return
	case tooLarge:
		rq.reject("body_too_large", api.Errorf(api.ErrTooLarge, "request_too_large",
			fmt.Sprintf("the request body is larger than %s", config.ByteSize(rq.cs.MaxRequestBody))))
		return
	}
	req, perr := rq.in.Parse(rq.ep, body)
	if perr != nil {
		rq.reject("bad_request", perr)
		return
	}
	req.Raw = body
	server := trace.SpanFromContext(rq.ctx())
	if rq.g.log.Enabled(rq.ctx(), logging.LevelTrace) {
		rq.g.log.Log(rq.ctx(), logging.LevelTrace, "request body", "client", rq.client, "body", string(body))
	}
	route, reason := rq.g.router.Resolve(req.Model, rq.access())
	rq.resolved(req.Model, route)
	rq.live.Routed(observe.CallRoute{
		Model: req.Model, Stream: req.Stream, Alias: route.Alias, Backend: route.Backend, BackendModel: route.Model,
		ModelLabel: modelLabel(route),
	})
	if reason != "" {
		rq.reject(reason, routeError(reason, req.Model))
		return
	}
	be := rq.g.backends[route.Backend]
	rq.backend = route.Backend
	server.SetAttributes(attribute.String("aigw.backend", route.Backend))
	c := &call{request: rq, be: be, route: route, req: req}
	if !c.choosePath() {
		rq.reject("no_translator", api.Errorf(api.ErrBadRequest, "unsupported_api",
			fmt.Sprintf("model %q: its backend doesn't speak the %s API, and aigw can't translate to one it speaks", req.Model, rq.mod.Name())))
		return
	}
	if !c.maySpend() {
		return
	}
	c.run()
}

// choosePath picks how the call reaches the backend: straight through when it speaks the client's API, else through
// a translator to one it speaks.
func (c *call) choosePath() bool {
	in := c.mod.Name()
	if c.be.Speaks(in) {
		c.out, c.upAPI = c.mod.Outbound(), in
		return true
	}
	for _, a := range c.be.APIs() {
		t, ok := c.g.o.Modules.Translator(in, a)
		if !ok {
			continue
		}
		m, ok := c.g.o.Modules.Module(a)
		if !ok {
			continue
		}
		c.out, c.tr, c.upAPI = m.Outbound(), t, a
		return true
	}
	return false
}

// translateRequest converts the client's request into the backend's API, parsed by that API's own module.
func (c *call) translateRequest() (*api.Request, error) {
	op, body, err := c.tr.Request(c.req)
	if err != nil {
		return nil, err
	}
	m, _ := c.g.o.Modules.Module(c.upAPI)
	for _, ep := range m.Inbound().Endpoints() {
		if ep.Op == op && ep.Kind == api.KindInference {
			r, perr := m.Inbound().Parse(ep, body)
			if perr != nil {
				return nil, perr
			}
			r.Raw = body
			return r, nil
		}
	}
	return nil, fmt.Errorf("the %s API has no endpoint %q", c.upAPI, op)
}

// captureMode is the call's content capture: the client's setting, else the backend's, else the global one.
func (c *call) captureMode() config.CaptureMode {
	switch {
	case c.cs.CaptureContent != "":
		return c.cs.CaptureContent
	case c.be.Settings.CaptureContent != "":
		return c.be.Settings.CaptureContent
	}
	return c.g.capture
}

func (c *call) run() {
	c.mode = c.captureMode()
	c.upReq = c.req
	if c.tr != nil {
		r, err := c.translateRequest()
		if err != nil {
			c.reject("bad_request", api.Errorf(api.ErrBadRequest, "untranslatable_request", err.Error()))
			return
		}
		c.upReq = r
	}
	body, injected, err := c.out.Prepare(c.upReq, c.route.Model, api.PrepareOptions{InjectStreamUsage: c.be.Settings.InjectStreamUsage})
	if err != nil {
		c.reject("bad_request", api.Errorf(api.ErrBadRequest, "invalid_request", err.Error()))
		return
	}
	c.upBody = body
	c.g.obs.RequestStarted(c.client, c.be.Name, c.alias)
	if injected {
		c.g.obs.StreamUsageInjected(c.be.Name)
	}
	c.startSpan()
	responseModel := ""
	if c.g.cfg.Routing.RewriteResponseModel {
		responseModel = c.req.Model
	}
	c.pres = c.in.NewPresenter(c.req, api.PresentOptions{
		ResponseModel: responseModel, ForwardUsage: c.cs.ForwardUsage == config.ForwardUsageAlways,
		HideCosts: !c.cs.SeesCosts,
	})
	if c.g.cfg.Costs.Enabled {
		if p, ok := c.be.Settings.PriceFor(c.route.Model); ok {
			v := p.Values()
			c.price = &v
		}
	}
	c.observer = c.out.NewObserver(c.upReq, c.mode.Any())

	ctx, cancel := context.WithTimeoutCause(c.spanCtx, c.be.Settings.RequestTimeout, errRequestTimeout)
	defer cancel()
	c.exchange(ctx)
	c.finish()
}

// startSpan starts the GenAI CLIENT span for the logical call, which every attempt and wait falls under.
func (c *call) startSpan() {
	c.started = time.Now()
	host, port := c.be.ServerAddress(c.upAPI)
	provider := c.out.Provider()
	if c.be.Provider != "" {
		provider = c.be.Provider
	}
	model := modelLabel(c.route)
	c.labels = observe.GenAILabels{
		Operation: string(c.ep.Operation), Provider: provider, Model: model, ServerAddress: host,
		Client: c.client, Backend: c.be.Name, API: c.ep.Name, Alias: c.route.Alias,
	}
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", string(c.ep.Operation)),
		attribute.String("gen_ai.provider.name", provider),
		attribute.String("gen_ai.request.model", c.route.Model),
		attribute.Bool("gen_ai.request.stream", c.req.Stream),
		attribute.String("server.address", host),
		attribute.Int("server.port", port),
		attribute.String("aigw.backend", c.be.Name),
	}
	if c.route.Alias != "" {
		attrs = append(attrs, attribute.String("aigw.alias.name", c.route.Alias))
	}
	attrs = append(attrs, paramAttributes(c.upReq.Params)...)
	attrs = append(attrs, c.out.SpanAttributes(c.upReq)...)
	c.spanCtx, c.span = c.g.tracer.Start(c.ctx(), string(c.ep.Operation)+" "+c.route.Model,
		trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

// modelLabel is a route's model as the metrics label it: a forwarded name a client made up shares "other"; an alias's
// target is bounded by the config, so it keeps its name.
func modelLabel(r router.Route) string {
	if r.Forwarded && r.Alias == "" {
		return observe.OtherModel
	}
	return r.Model
}

func paramAttributes(p api.Params) []attribute.KeyValue {
	var out []attribute.KeyValue
	f := func(k string, v *float64) {
		if v != nil {
			out = append(out, attribute.Float64(k, *v))
		}
	}
	i := func(k string, v *int64) {
		if v != nil {
			out = append(out, attribute.Int64(k, *v))
		}
	}
	f("gen_ai.request.temperature", p.Temperature)
	f("gen_ai.request.top_p", p.TopP)
	f("gen_ai.request.frequency_penalty", p.FrequencyPenalty)
	f("gen_ai.request.presence_penalty", p.PresencePenalty)
	i("gen_ai.request.max_tokens", p.MaxTokens)
	i("gen_ai.request.seed", p.Seed)
	i("gen_ai.request.choice.count", p.ChoiceCount)
	i("gen_ai.request.top_k", p.TopK)
	if len(p.StopSequences) > 0 {
		out = append(out, attribute.StringSlice("gen_ai.request.stop_sequences", p.StopSequences))
	}
	if p.ReasoningLevel != "" {
		out = append(out, attribute.String("gen_ai.request.reasoning.level", p.ReasoningLevel))
	}
	if p.PreviousResponseID != "" {
		out = append(out, attribute.String("gen_ai.request.previous_response.id", p.PreviousResponseID))
	}
	if p.OutputType != "" {
		out = append(out, attribute.String("gen_ai.output.type", p.OutputType))
	}
	if len(p.EncodingFormats) > 0 {
		out = append(out, attribute.StringSlice("gen_ai.request.encoding_formats", p.EncodingFormats))
	}
	return out
}

// attempt is one try at the backend.
type attempt struct {
	resp      *http.Response
	body      []byte // a non-stream response, read whole
	outcome   string
	status    int
	retryWait time.Duration // the backend's Retry-After, or 0
	err       error
	span      trace.Span
	cancel    context.CancelCauseFunc
	// answered is set once the backend answered 2xx: a failure after that isn't retried.
	answered bool
}

// exchange calls the backend, retrying what may be retried, and answers the client.
func (c *call) exchange(ctx context.Context) {
	s := c.be.Settings
	var last *attempt
	for n := 0; ; n++ {
		c.live.Attempt(n + 1)
		a := c.try(ctx, n)
		last = a
		c.attempts = n + 1
		c.g.obs.UpstreamAttempt(c.be.Name, a.outcome)
		if a.outcome == "ok" {
			break
		}
		reason := retryReason(a, s.RetryOnStatus)
		if reason == "" || n >= s.RetryMax || ctx.Err() != nil {
			break
		}
		wait := backoff(n, s.RetryInitial, s.RetryMaxWait, a.retryWait)
		if dl, ok := ctx.Deadline(); ok && time.Until(dl) <= wait {
			break // no time left to wait and try again
		}
		a.end()
		c.retriedOn = reason
		c.g.obs.UpstreamRetry(c.be.Name, reason, wait)
		c.live.Retrying(reason, wait)
		if err := c.g.clk.Sleep(ctx, wait); err != nil {
			break
		}
	}
	c.respond(ctx, last)
}

// try makes one attempt: an HTTP CLIENT span under the GenAI span, the request with the backend's credentials and the
// trace context, and for a non-stream response its whole body.
func (c *call) try(parent context.Context, n int) *attempt {
	host, port := c.be.ServerAddress(c.upAPI)
	target := c.be.URL(c.upAPI, c.out.Path(c.upReq.Endpoint))
	attrs := []attribute.KeyValue{
		attribute.String("http.request.method", http.MethodPost), attribute.String("url.full", target),
		attribute.String("server.address", host), attribute.Int("server.port", port),
	}
	if n > 0 {
		attrs = append(attrs, attribute.Int("http.request.resend_count", n))
	}
	ctx, span := c.g.tracer.Start(parent, http.MethodPost, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	ctx, cancel := context.WithCancelCause(ctx)
	a := &attempt{span: span, cancel: cancel}
	req, err := c.be.NewRequest(ctx, http.MethodPost, target, c.upBody, c.r.Header)
	if err != nil {
		a.outcome, a.err = "connect_error", err
		return a
	}
	c.g.prop.Inject(ctx, propagation.HeaderCarrier(req.Header))
	start := time.Now()
	resp, err := c.be.Do(req)
	if err != nil {
		a.outcome, a.err = c.errorOutcome(ctx, err), err
		c.g.obs.HTTPClientRequest(c.be.Name, host, 0, a.outcome, time.Since(start))
		span.SetAttributes(attribute.String("error.type", a.outcome))
		span.SetStatus(codes.Error, err.Error())
		return a
	}
	a.resp, a.status = resp, resp.StatusCode
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	// failed ends an attempt that got an answer aigw can't pass on: no status to relay, the call fails as one that got
	// none.
	failed := func(outcome string, err error) *attempt {
		a.outcome, a.err, a.status, a.body = outcome, err, 0, nil
		c.g.obs.HTTPClientRequest(c.be.Name, host, resp.StatusCode, outcome, time.Since(start))
		span.SetAttributes(attribute.String("error.type", outcome))
		span.SetStatus(codes.Error, err.Error())
		return a
	}
	isEventStream := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	switch {
	case resp.StatusCode < 200:
		// A 1xx final answer, 101 Switching Protocols say, hands over the raw connection, which no timeout covers:
		// close it unread.
		_ = resp.Body.Close()
		return failed("bad_response", fmt.Errorf("the backend answered %s", resp.Status))
	case resp.StatusCode < 300 && c.isStream(resp):
		a.outcome = "ok"
		c.g.obs.HTTPClientRequest(c.be.Name, host, resp.StatusCode, "", time.Since(start))
		return a // the body is relayed, and the span ended, when the stream ends
	case resp.StatusCode < 300 && isEventStream:
		// A stream for a request that isn't one: aigw would buffer it whole and could observe none of it.
		_ = resp.Body.Close()
		return failed("bad_response", errors.New("the backend answered with a stream to a request that isn't streamed"))
	case resp.StatusCode < 300:
		// The backend has answered, and has usually done (and billed) the work: whatever goes wrong now, the attempt
		// isn't retried.
		a.answered = true
		c.live.Responding(resp.StatusCode)
		a.body, err = readWhole(ctx, resp.Body, c.be.Settings.MaxResponseBody)
		_ = resp.Body.Close()
		switch {
		case errors.Is(err, errTooLarge):
			return failed("response_too_large", err)
		case err != nil:
			// A body cut short is no answer, rather than a truncated body passed on with the backend's 200.
			return failed(c.errorOutcome(ctx, err), err)
		}
		a.outcome = "ok"
		c.g.obs.HTTPClientRequest(c.be.Name, host, resp.StatusCode, "", time.Since(start))
	default:
		a.body, _ = io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		_ = resp.Body.Close()
		a.outcome = statusOutcome(resp.StatusCode)
		a.retryWait = retryAfter(resp.Header.Get("Retry-After"))
		errType := strconv.Itoa(resp.StatusCode)
		c.g.obs.HTTPClientRequest(c.be.Name, host, resp.StatusCode, errType, time.Since(start))
		span.SetAttributes(attribute.String("error.type", errType))
		if resp.StatusCode >= 500 {
			span.SetStatus(codes.Error, resp.Status)
		}
	}
	span.End()
	return a
}

// errTooLarge is a response body over the backend's max_response_body.
var errTooLarge = errors.New("the backend's response is larger than max_response_body")

// readWhole reads a response body that isn't streamed, up to limit bytes (after any decompression), failing with
// errTooLarge past it. net/http's transport can report a read its context cut short as a clean end of the body, so a
// body counts as whole only while the attempt's context is live; once it's done, its cause is the error.
func readWhole(ctx context.Context, r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	switch {
	case err == nil && ctx.Err() != nil:
		err = context.Cause(ctx)
	case err == nil && int64(len(b)) > limit:
		err = errTooLarge
	}
	return b, err
}

func (a *attempt) end() {
	if a.span != nil {
		a.span.End()
	}
}

// isStream reports whether a successful response is a stream to relay.
func (c *call) isStream(resp *http.Response) bool {
	return c.req.Stream && strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
}

// errorOutcome classifies a failed attempt, telling a shutdown from a client going away.
func (c *call) errorOutcome(ctx context.Context, err error) string {
	return backend.ErrorClass(ctx, err)
}

func statusOutcome(status int) string {
	switch status {
	case 429:
		return "status_429"
	case 500:
		return "status_500"
	case 502:
		return "status_502"
	case 503:
		return "status_503"
	case 504:
		return "status_504"
	}
	if status >= 500 {
		return "status_5xx"
	}
	return "status_4xx"
}

// retryReason is why a failed attempt may be retried, or "" when it may not.
func retryReason(a *attempt, onStatus []int) string {
	if a.answered {
		return ""
	}
	switch a.outcome {
	case "connect_error":
		return "connect"
	case "connection_lost":
		return "connection_lost"
	}
	if a.status != 0 && slices.Contains(onStatus, a.status) {
		switch a.status {
		case 429, 502, 503, 504:
			return "status_" + strconv.Itoa(a.status)
		}
		return "status_other"
	}
	return ""
}

// backoff is the wait before retry n+1: exponential with full jitter, or the backend's Retry-After, capped either way.
func backoff(n int, initial, maxWait, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return min(retryAfter, maxWait)
	}
	ceiling := initial << min(n, 30)
	if ceiling <= 0 || ceiling > maxWait {
		ceiling = maxWait
	}
	return time.Duration(rand.Int64N(int64(ceiling) + 1)) //nolint:gosec // jitter needs no cryptographic randomness
}

// retryAfter reads Retry-After: seconds, or an HTTP date.
func retryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0)
	}
	return 0
}

// respond answers the client from the last attempt.
func (c *call) respond(ctx context.Context, a *attempt) {
	switch {
	case a.outcome == "ok" && a.resp != nil && a.body == nil && c.isStream(a.resp):
		c.relay(ctx, a)
	case a.outcome == "ok":
		c.observer.Body(a.body)
		c.presentCost()
		body := a.body
		if c.tr != nil {
			tb, err := c.tr.Body(body)
			if err != nil {
				c.fail(api.Errorf(api.ErrBadGateway, "untranslatable_response", "the backend's response couldn't be translated"), "backend_error", "untranslatable")
				return
			}
			body = tb
		}
		body = c.pres.Body(body)
		c.copyHeaders(a.resp.Header)
		c.writeDeadline()
		c.w.WriteHeader(a.status)
		_, _ = c.w.Write(body)
		c.status, c.outcome = a.status, "ok"
		c.traceBody("response body", a.body)
	case a.status != 0:
		// The backend answered with an error: its status and body go to the client as they are.
		c.copyHeaders(a.resp.Header)
		c.w.WriteHeader(a.status)
		_, _ = c.w.Write(a.body)
		c.status, c.errType = a.status, strconv.Itoa(a.status)
		c.outcome = "backend_error"
		if c.attempts > 1 && c.retriedOn != "" && retryReason(a, c.be.Settings.RetryOnStatus) != "" {
			c.outcome = "retries_exhausted"
			c.g.obs.UpstreamRetriesExhausted(c.be.Name)
		}
		c.traceBody("error body", a.body)
	default:
		c.failAttempt(ctx, a)
	}
}

// failAttempt answers a call whose last attempt got no response.
func (c *call) failAttempt(ctx context.Context, a *attempt) {
	cause := context.Cause(ctx)
	switch {
	case shuttingDown(c.ctx()):
		c.fail(api.Errorf(api.ErrUnavailable, "shutting_down", "aigw is shutting down; try again"), "shutdown", "shutdown")
	case a.outcome == "cancelled" || c.ctx().Err() != nil:
		c.outcome, c.errType, c.status = "cancelled", "cancelled", 499
	case errors.Is(cause, errRequestTimeout) || a.outcome == "timeout":
		c.fail(api.Errorf(api.ErrTimeout, "timeout", fmt.Sprintf("the backend didn't finish within %s", c.be.Settings.RequestTimeout)), "timeout", "timeout")
	case a.outcome == "response_too_large":
		c.fail(api.Errorf(api.ErrBadGateway, "response_too_large", fmt.Sprintf("the backend's response is larger than %s (max_response_body)",
			config.ByteSize(c.be.Settings.MaxResponseBody))), "backend_error", a.outcome)
	case a.outcome == "bad_response":
		c.fail(api.Errorf(api.ErrBadGateway, "bad_backend_response", fmt.Sprintf("the backend's answer can't be passed on: %v", a.err)), "backend_error", a.outcome)
	default:
		outcome := "upstream_unreachable"
		if c.attempts > 1 && c.retriedOn != "" {
			outcome = "retries_exhausted"
			c.g.obs.UpstreamRetriesExhausted(c.be.Name)
		}
		msg := fmt.Sprintf("the backend couldn't be reached (%s)", a.outcome)
		if a.answered {
			msg = fmt.Sprintf("the backend's answer broke off (%s)", a.outcome)
		}
		c.fail(api.Errorf(api.ErrBadGateway, "backend_unreachable", msg), outcome, a.outcome)
	}
	a.end()
}

// fail answers the client with an error aigw produced.
func (c *call) fail(e *api.Error, outcome, errType string) {
	c.outcome, c.errType, c.status = outcome, errType, e.Status
	if !c.streamed {
		c.in.WriteError(c.w, e, "")
	}
}

// copyHeaders passes the backend's forwardable response headers to the client.
func (c *call) copyHeaders(h http.Header) {
	for _, k := range append([]string{"Content-Type", "X-Request-Id"}, c.be.Settings.ToClient...) {
		if v := h.Values(k); len(v) > 0 {
			c.w.Header()[http.CanonicalHeaderKey(k)] = slices.Clone(v)
		}
	}
}

// relay passes a stream to the client event by event, flushing after each, observing the backend's side.
func (c *call) relay(ctx context.Context, a *attempt) {
	defer a.resp.Body.Close()
	defer a.end()
	c.g.obs.StreamActive(c.be.Name, 1)
	defer c.g.obs.StreamActive(c.be.Name, -1)
	c.copyHeaders(a.resp.Header)
	c.w.Header().Set("Cache-Control", "no-cache")
	c.w.Header().Set("X-Accel-Buffering", "no")
	c.writeDeadline()
	c.w.WriteHeader(a.status)
	c.status, c.streamed = a.status, true
	c.live.Responding(a.status)
	rc := http.NewResponseController(c.w)
	_ = rc.Flush()

	idle := time.AfterFunc(c.be.Settings.StreamIdleTimeout, func() { a.cancel(errStreamIdle) })
	defer idle.Stop()
	reader := sse.NewReader(a.resp.Body)
	var lastChunk time.Time
	tracing := c.g.log.Enabled(ctx, logging.LevelTrace)
	for {
		ev, err := reader.Next()
		if err != nil {
			c.endStream(ctx, a, err)
			return
		}
		idle.Reset(c.be.Settings.StreamIdleTimeout)
		info := c.observer.Event(ev)
		if info.Usage {
			c.presentCost()
			if u := c.observer.Result().Usage; u != nil {
				c.live.Usage(*u)
			}
		}
		if info.Content {
			c.live.Chunk()
			now := time.Now()
			if c.ttfc == 0 {
				c.ttfc = now.Sub(c.started)
			} else {
				c.g.obs.OutputChunkGap(c.labels, now.Sub(lastChunk))
			}
			lastChunk = now
			c.chunks++
		}
		if tracing {
			c.g.log.Log(ctx, logging.LevelTrace, "stream event", "event", ev.Name, "data", string(ev.Data))
		}
		events := []sse.Event{ev}
		if c.tr != nil {
			if events, err = c.tr.Events(ev); err != nil {
				a.cancel(err)
				c.outcome, c.errType = "backend_error", "untranslatable"
				return
			}
		}
		for _, e := range events {
			presented, pinfo := c.pres.Event(e)
			if pinfo.DroppedUsage {
				c.g.obs.StreamUsageDropped(c.be.Name)
			}
			for _, p := range presented {
				c.writeDeadline()
				if err := sse.Write(c.w, p); err != nil {
					a.cancel(errClientGone)
					c.outcome, c.errType = "cancelled", "cancelled"
					return
				}
				c.g.obs.StreamEvent(c.be.Name, c.ep.Name)
			}
		}
		_ = rc.Flush()
	}
}

// endStream decides how a stream ended: by its end, or by the idle timeout, the request timeout, the client, a
// shutdown, or the backend dropping it.
func (c *call) endStream(ctx context.Context, a *attempt, err error) {
	// net/http's transport can report a body read its context cut short as a clean end of stream, so an end counts as
	// complete only while the attempt's context is live; once it's done, its cause says how the stream ended.
	attemptCause := context.Cause(a.resp.Request.Context())
	if errors.Is(err, io.EOF) && attemptCause == nil {
		c.outcome = "ok"
		return
	}
	switch {
	case errors.Is(attemptCause, errStreamIdle):
		c.outcome, c.errType = "stream_idle_timeout", "stream_idle_timeout"
	case shuttingDown(c.ctx()):
		c.outcome, c.errType = "shutdown", "shutdown"
	case c.ctx().Err() != nil:
		c.outcome, c.errType = "cancelled", "cancelled"
	case errors.Is(context.Cause(ctx), errRequestTimeout):
		c.outcome, c.errType = "timeout", "timeout"
	default:
		c.outcome, c.errType = "upstream_unreachable", "connection_lost"
	}
	a.span.SetAttributes(attribute.String("error.type", c.errType))
	a.span.SetStatus(codes.Error, err.Error())
}

func (c *call) traceBody(msg string, body []byte) {
	if c.g.log.Enabled(c.ctx(), logging.LevelTrace) {
		c.g.log.Log(c.ctx(), logging.LevelTrace, msg, "client", c.client, "backend", c.be.Name, "body", string(body))
	}
}

// decideCost decides what the call cost from what the backend's response showed so far, and whether the call failed.
func (c *call) decideCost(res api.Observation, failed bool) cost.Decision {
	return cost.Decide(res.Usage, c.price, res.ProviderCost, c.be.Settings.Currency, failed)
}

// presentCost hands the presenter the call's cost as soon as its usage is known, before the body or event that
// carries the usage is presented, so the client gets the cost in the same usage object.
func (c *call) presentCost() {
	if c.g.cfg.Costs.Enabled {
		c.pres.SetCost(c.decideCost(c.observer.Result(), false).ForClient())
	}
}

// costAttributes are the call's cost on its GenAI span and events: the amount, its currency and source, and for a
// computed cost its breakdown by token class; or why the cost isn't known.
func (c *call) costAttributes() []attribute.KeyValue {
	if !c.g.cfg.Costs.Enabled {
		return nil
	}
	d := c.cost
	if !d.Known {
		return []attribute.KeyValue{attribute.String("aigw.cost.missing", d.Missing)}
	}
	out := []attribute.KeyValue{
		attribute.Float64("aigw.cost.amount", d.Amount), attribute.String("aigw.cost.currency", d.Currency),
		attribute.String("aigw.cost.source", d.Source),
	}
	if b := d.Breakdown; b != nil {
		out = append(out,
			attribute.Float64("aigw.cost.input", b.Input), attribute.Float64("aigw.cost.cache_read", b.CacheRead),
			attribute.Float64("aigw.cost.cache_write", b.CacheWrite), attribute.Float64("aigw.cost.output", b.Output),
			attribute.Float64("aigw.cost.reasoning", b.Reasoning), attribute.Float64("aigw.cost.request", b.Request))
	}
	if d.Upstream != nil {
		out = append(out, attribute.Float64("aigw.cost.upstream", *d.Upstream))
	}
	return out
}

// recordCost reports the call's cost decision, its cost when known, and token counts that didn't add up, and counts the
// cost against what the client spent.
func (c *call) recordCost() {
	d := c.cost
	c.g.obs.CostDecision(c.be.Name, c.labels.Model, d.Decision)
	if d.Known {
		c.g.obs.Cost(c.labels, d.Currency, d.Source, d.Amount)
	}
	if d.Breakdown != nil && d.Breakdown.Clamped {
		c.g.obs.CostClamped(c.be.Name)
	}
	c.charge()
}

// finish records the call: the GenAI span's response attributes, the GenAI and request metrics, and the log line.
func (c *call) finish() {
	res := c.observer.Result()
	if c.outcome == "ok" && res.ErrorMessage != "" {
		c.errType = "backend_error"
	}
	if c.g.cfg.Costs.Enabled {
		c.cost = c.decideCost(res, c.outcome != "ok" || c.errType != "")
	}
	if c.outcome == "ok" && c.req.Stream && c.streamed && res.Usage == nil {
		c.g.obs.StreamUsageMissing(c.be.Name)
	}
	span := c.span
	if res.ResponseID != "" {
		span.SetAttributes(attribute.String("gen_ai.response.id", res.ResponseID))
	}
	if res.ResponseModel != "" {
		span.SetAttributes(attribute.String("gen_ai.response.model", res.ResponseModel))
	}
	if len(res.FinishReasons) > 0 {
		span.SetAttributes(attribute.StringSlice("gen_ai.response.finish_reasons", res.FinishReasons))
	}
	if c.ttfc > 0 {
		span.SetAttributes(attribute.Float64("gen_ai.response.time_to_first_chunk", c.ttfc.Seconds()))
	}
	if u := res.Usage; u != nil {
		span.SetAttributes(attribute.Int64("gen_ai.usage.input_tokens", u.Input), attribute.Int64("gen_ai.usage.output_tokens", u.Output))
		if u.CacheRead > 0 {
			span.SetAttributes(attribute.Int64("gen_ai.usage.cache_read.input_tokens", u.CacheRead))
		}
		if u.CacheWrite > 0 {
			span.SetAttributes(attribute.Int64("gen_ai.usage.cache_write.input_tokens", u.CacheWrite))
		}
		if u.Reasoning > 0 {
			span.SetAttributes(attribute.Int64("gen_ai.usage.reasoning.output_tokens", u.Reasoning))
		}
	}
	span.SetAttributes(attribute.Int("aigw.attempts", c.attempts), attribute.Int("aigw.chunks", c.chunks))
	span.SetAttributes(c.costAttributes()...)
	errType := c.errType
	if c.outcome != "ok" && errType == "" {
		errType = c.outcome
	}
	if errType != "" {
		span.SetAttributes(attribute.String("error.type", errType))
		span.SetStatus(codes.Error, c.outcome)
		trace.SpanFromContext(c.ctx()).SetAttributes(attribute.String("error.type", errType))
	}
	c.recordContent(res)
	span.End()

	inf := observe.Inference{Labels: c.labels, ErrorType: errType, Duration: time.Since(c.started), TimeToFirstChunk: c.ttfc, Usage: res.Usage}
	if c.ep.Operation == api.OpEmbeddings {
		c.g.obs.Embeddings(inf)
	} else {
		c.g.obs.Inference(inf)
	}
	c.g.obs.RequestFinished(c.client, c.be.Name, c.ep.Name, c.outcome, c.alias)
	if c.g.cfg.Costs.Enabled {
		c.recordCost()
	}
	end := observe.CallEnd{
		Labels: c.labels, Outcome: c.outcome, ErrorType: errType, Status: c.status, Attempts: c.attempts,
		Duration: inf.Duration, TimeToFirstChunk: c.ttfc, Usage: res.Usage, FinishReasons: res.FinishReasons,
		ResponseModel: res.ResponseModel,
	}
	if c.g.cfg.Costs.Enabled {
		if c.cost.Known {
			end.Cost = &observe.CallCost{Amount: c.cost.Amount, Currency: c.cost.Currency, Source: c.cost.Source}
		} else {
			end.CostMissing = c.cost.Missing
		}
	}
	c.live.Finished(end)
	var extra []any
	extra = append(extra, "stream", c.req.Stream, "attempts", c.attempts)
	if u := res.Usage; u != nil {
		extra = append(extra, "input_tokens", u.Input, "output_tokens", u.Output)
	}
	if c.ttfc > 0 {
		extra = append(extra, "time_to_first_chunk", c.ttfc)
	}
	if errType != "" {
		extra = append(extra, "error_type", errType)
	}
	if c.g.cfg.Costs.Enabled {
		if c.cost.Known {
			extra = append(extra, "cost", c.cost.Amount, "cost_currency", c.cost.Currency, "cost_source", c.cost.Source)
		} else {
			extra = append(extra, "cost_missing", c.cost.Missing)
		}
	}
	c.logLine(c.status, c.outcome, extra)
}
