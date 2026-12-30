package metrics

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.yaml.in/yaml/v3"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

var _ observe.All = (*Metrics)(nil)

// Bounds are what the config and the code bound the labels by, for creating every series at zero at startup.
type Bounds struct {
	// Clients are the client names, and for each what it may use: its backends and its models.
	Clients map[string]config.Access
	// Limited are the clients with a spending limit.
	Limited []string
	// Backends are the backend names.
	Backends []string
	// APIs are the inbound API endpoints, as aigw_api labels them; InferenceAPIs the inference endpoints among them, and
	// ModelAPIs the endpoints whose requests name a model (the inference endpoints and showing one model).
	APIs, InferenceAPIs, ModelAPIs []string
	// Aliases are the aliases, each with its target's backend, in config order.
	Aliases []AliasBound
	// PricedModels are, by backend, the models a configured price applies to, as far as the config names them. Those a
	// poll finds come through ModelPriced.
	PricedModels map[string][]string
	// Realms, Schemes, AuthResults and LogLevels, Components come from the packages that use them.
	Realms, Schemes, AuthResults []string
	LogLevels, Components        []string
	// UI is set when the web UI is on, so its series exist.
	UI bool
	// Store is set when aigw has a store, so its series exist; StoreClients when clients can be made in the web UI.
	Store        bool
	StoreClients bool
}

// AliasBound is an alias and its target's backend and model.
type AliasBound struct {
	Name, Backend, Model string
}

// aliasReasons are the refusals of a request that can follow an alias's resolution. A client that may not use its target, the
// backend or the model, never resolves it: the alias is invisible to that client.
var aliasReasons = []string{"backend_unavailable", "unknown_model", "no_translator", "bad_request", "spending_limit", "spending_currency"}

// Init creates every series whose labels the bounds fix, at zero.
func (m *Metrics) Init(b Bounds) {
	for _, realm := range b.Realms {
		for _, scheme := range b.Schemes {
			for _, result := range b.AuthResults {
				m.authAttempts.WithLabelValues(realm, scheme, result)
			}
		}
	}
	for _, r := range []string{"hit", "miss"} {
		m.authCacheLookups.WithLabelValues(r)
	}
	for _, k := range []string{"preflight", "request"} {
		for _, r := range []string{"allowed", "denied"} {
			m.cors.WithLabelValues(k, r)
		}
	}
	for _, r := range observe.AuthCacheEvictionReasons {
		m.authCacheEvict.WithLabelValues(r)
	}
	m.clientsMu.Lock()
	m.bounds, m.known = b, map[string][]string{}
	for client, access := range b.Clients {
		m.initClient(client, access)
	}
	for _, client := range b.Limited {
		m.initLimited(client)
	}
	m.clientsMu.Unlock()
	for _, a := range b.Aliases {
		m.aliasAvailable.WithLabelValues(a.Name, a.Backend)
	}
	for _, backend := range b.Backends {
		for _, o := range observe.AttemptOutcomes {
			m.attempts.WithLabelValues(backend, o)
		}
		for _, r := range observe.RetryReasons {
			m.retries.WithLabelValues(backend, r)
		}
		m.retriesExhausted.WithLabelValues(backend)
		m.costClamped.WithLabelValues(backend)
		for _, reused := range []string{"true", "false"} {
			m.connections.WithLabelValues(backend, reused)
		}
		m.streamsActive.WithLabelValues(backend)
		for _, api := range b.APIs {
			m.streamEvents.WithLabelValues(backend, api)
		}
		m.usageInjected.WithLabelValues(backend)
		m.usageDropped.WithLabelValues(backend)
		m.usageMissing.WithLabelValues(backend)
		for _, o := range observe.PollOutcomes {
			m.polls.WithLabelValues(backend, o)
		}
		for _, c := range []string{"added", "removed"} {
			m.modelChanges.WithLabelValues(backend, c)
		}
		m.backendReady.WithLabelValues(backend)
		m.backendUp.WithLabelValues(backend)
		m.backendModels.WithLabelValues(backend)
		for _, model := range b.PricedModels[backend] {
			m.ModelPriced(backend, model)
		}
	}
	for _, s := range observe.ContentSignals {
		m.contentCaptured.WithLabelValues(s)
		m.contentBytes.WithLabelValues(s)
		m.contentTruncated.WithLabelValues(s)
	}
	for _, e := range observe.GenAIEvents {
		m.genaiEvents.WithLabelValues(e)
	}
	for _, d := range []string{"record", "drop"} {
		for _, p := range []string{"none", "sampled", "not_sampled"} {
			m.sampling.WithLabelValues(d, p)
		}
	}
	for _, s := range observe.Signals {
		for _, o := range []string{"ok", "error"} {
			m.exports.WithLabelValues(s, o)
		}
		m.exportedItems.WithLabelValues(s)
		m.dropped.WithLabelValues(s)
		m.queue.WithLabelValues(s)
	}
	for _, l := range b.LogLevels {
		for _, c := range append([]string{""}, b.Components...) {
			m.logLines.WithLabelValues(l, c)
		}
	}
	if b.UI {
		for _, r := range observe.UISessionEndReasons {
			m.uiSessionEnds.WithLabelValues(r)
		}
		for _, r := range observe.UIRefusals {
			m.uiRefused.WithLabelValues(r)
		}
		for _, r := range observe.UIStreamRefusals {
			m.uiStreamRefuse.WithLabelValues(r)
		}
		for _, r := range observe.UIStreamEndReasons {
			m.uiStreamEnds.WithLabelValues(r)
		}
		for _, e := range observe.UIEvents {
			m.uiStreamEvents.WithLabelValues(e)
		}
		for _, k := range observe.UIRestoreKinds {
			for _, r := range observe.UIRestoreResults {
				m.uiRestored.WithLabelValues(k, r)
			}
		}
		for _, a := range observe.UIActions {
			for _, r := range observe.UIActionResults {
				m.uiActions.WithLabelValues(a, r)
			}
		}
	}
	for _, src := range observe.ClientSources {
		m.clientsGauge.WithLabelValues(src)
	}
	if b.StoreClients {
		for _, r := range observe.HeldBackReasons {
			m.heldBack.WithLabelValues(r)
		}
	}
	if b.Store {
		for _, op := range observe.StoreOperations {
			m.storeOpDur.WithLabelValues(op)
			for _, o := range observe.StoreOutcomes {
				m.storeOps.WithLabelValues(op, o)
			}
		}
		for _, s := range observe.StoreSurfaces {
			m.storeRefused.WithLabelValues(s)
		}
	}
}

// ConfigLoaded records the config in force: its hash, when it was loaded, its size, and its security relaxations.
func (m *Metrics) ConfigLoaded(cfg *config.Config, relaxed map[string][]string, at time.Time) {
	b, _ := yaml.Marshal(cfg)
	sum := sha256.Sum256(b)
	m.configInfo.Reset()
	m.configInfo.WithLabelValues(hex.EncodeToString(sum[:])[:12]).Set(1)
	m.configLoaded.Set(float64(at.Unix()))
	m.configClients.Set(float64(len(cfg.Clients)))
	m.configBackends.Set(float64(len(cfg.Backends)))
	m.configAliases.Set(float64(len(cfg.Aliases)))
	prices := 0
	for _, b := range cfg.Backends {
		if b.Costs != nil {
			prices += len(b.Costs.Prices)
		}
	}
	m.configPrices.Set(float64(prices))
	m.aliasInfo.Reset()
	for _, a := range cfg.Aliases {
		backend, model, _ := a.Split()
		m.aliasInfo.WithLabelValues(a.Name, backend, model).Set(1) // one series per alias: no label switch applies
	}
	m.relaxed.Reset()
	for _, s := range observe.RelaxedSettings {
		backends, on := relaxed[s]
		switch {
		case s == "insecure_skip_verify":
			for _, b := range backends {
				m.relaxed.WithLabelValues(s, b).Set(1)
			}
			if len(backends) == 0 {
				m.relaxed.WithLabelValues(s, "").Set(0)
			}
		case on:
			m.relaxed.WithLabelValues(s, "").Set(1)
		default:
			m.relaxed.WithLabelValues(s, "").Set(0)
		}
	}
}

// LogLine counts a log line, for logging's line counter.
func (m *Metrics) LogLine(level, component string) {
	m.logLines.WithLabelValues(level, component).Inc()
}

func (m *Metrics) AuthAttempt(realm, scheme, result string) {
	m.authAttempts.WithLabelValues(realm, scheme, result).Inc()
}

func (m *Metrics) AuthCacheLookup(hit bool) {
	r := "miss"
	if hit {
		r = "hit"
	}
	m.authCacheLookups.WithLabelValues(r).Inc()
}
func (m *Metrics) AuthCacheEntries(n int)          { m.authCacheEntries.Set(float64(n)) }
func (m *Metrics) AuthCacheEviction(reason string) { m.authCacheEvict.WithLabelValues(reason).Inc() }

func (m *Metrics) AuthSuperseded() { m.authSuperseded.Inc() }

func (m *Metrics) PasswordCheck(d time.Duration, result string) {
	m.pwDuration.WithLabelValues(result).Observe(d.Seconds())
}
func (m *Metrics) PasswordChecksWaiting(delta int)   { m.pwWaiting.Add(float64(delta)) }
func (m *Metrics) PasswordCheckWait(d time.Duration) { m.pwWait.Observe(d.Seconds()) }

func (m *Metrics) TraceSampled(decision, parent string) {
	m.sampling.WithLabelValues(decision, parent).Inc()
}

func (m *Metrics) TelemetryExport(signal, outcome string, items int, d time.Duration) {
	m.exports.WithLabelValues(signal, outcome).Inc()
	m.exportedItems.WithLabelValues(signal).Add(float64(items))
	m.exportDur.WithLabelValues(signal).Observe(d.Seconds())
}

func (m *Metrics) TelemetryDropped(signal string, n int) {
	m.dropped.WithLabelValues(signal).Add(float64(n))
}

func (m *Metrics) TelemetryQueue(signal string, n int) {
	m.queue.WithLabelValues(signal).Set(float64(n))
}

func (m *Metrics) HTTPRequest(method, route string, status int, d time.Duration, reqBytes, respBytes int64) {
	m.httpDuration.WithLabelValues(method, route, strconv.Itoa(status)).Observe(d.Seconds())
	m.httpReqSize.WithLabelValues(route).Observe(float64(reqBytes))
	m.httpResp.WithLabelValues(route).Observe(float64(respBytes))
}

func (m *Metrics) HTTPActive(route string, delta int) {
	m.httpActive.WithLabelValues(route).Add(float64(delta))
}

func (m *Metrics) CORS(kind, result string) { m.cors.WithLabelValues(kind, result).Inc() }

func (m *Metrics) RequestRejected(client, api, reason, alias string) {
	m.rejections.WithLabelValues(m.client(client), api, m.alias(alias), reason).Inc()
}

func (m *Metrics) RequestStarted(client, backend, alias string) {
	m.inflight.WithLabelValues(m.client(client), backend, m.alias(alias)).Inc()
}

func (m *Metrics) RequestFinished(client, backend, api, outcome, alias string) {
	m.inflight.WithLabelValues(m.client(client), backend, m.alias(alias)).Dec()
	m.requests.WithLabelValues(m.client(client), backend, api, m.alias(alias), outcome).Inc()
}

func (m *Metrics) genaiValues(l observe.GenAILabels) []string {
	return []string{l.Operation, l.Provider, m.model(l.Model), l.ServerAddress, m.client(l.Client), l.Backend, l.API, m.alias(l.Alias)}
}

// counts adds a token count, never a negative one, which would make the counter panic.
func counts(c *prometheus.CounterVec, v []string, n int64) {
	if n > 0 {
		c.WithLabelValues(v...).Add(float64(n))
	} else {
		c.WithLabelValues(v...)
	}
}

func (m *Metrics) Inference(i observe.Inference) {
	v := m.genaiValues(i.Labels)
	m.inferenceDuration.WithLabelValues(append(v, i.ErrorType)...).Observe(i.Duration.Seconds())
	if i.TimeToFirstChunk > 0 {
		m.ttfc.WithLabelValues(v...).Observe(i.TimeToFirstChunk.Seconds())
	}
	if u := i.Usage; u != nil {
		counts(m.usageIn, v, u.Input)
		counts(m.usageOut, v, u.Output)
		counts(m.usageCacheRead, v, u.CacheRead)
		counts(m.usageCacheWrite, v, u.CacheWrite)
		counts(m.usageReasoning, v, u.Reasoning)
		m.opInTokens.WithLabelValues(v...).Observe(float64(u.Input))
		m.opOutTokens.WithLabelValues(v...).Observe(float64(u.Output))
	}
}

func (m *Metrics) Cost(l observe.GenAILabels, currency, source string, amount float64) {
	v := append(m.genaiValues(l), currency, source)
	m.costTotal.WithLabelValues(v...).Add(amount)
	m.opCost.WithLabelValues(v...).Observe(amount)
}

func (m *Metrics) CostDecision(backend, model, decision string) {
	m.costDecisions.WithLabelValues(backend, m.model(model), decision).Inc()
}

func (m *Metrics) CostClamped(backend string) { m.costClamped.WithLabelValues(backend).Inc() }

func (m *Metrics) Embeddings(i observe.Inference) {
	v := m.genaiValues(i.Labels)
	m.embeddingsDuration.WithLabelValues(append(v, i.ErrorType)...).Observe(i.Duration.Seconds())
	if i.Usage != nil {
		m.embeddingsInTok.WithLabelValues(v...).Observe(float64(i.Usage.Input))
	}
}

func (m *Metrics) OutputChunkGap(l observe.GenAILabels, d time.Duration) {
	m.tpoc.WithLabelValues(m.genaiValues(l)...).Observe(d.Seconds())
}

func (m *Metrics) HTTPClientRequest(backend, serverAddress string, status int, errorType string, d time.Duration) {
	code := ""
	if status > 0 {
		code = strconv.Itoa(status)
	}
	m.httpClientDuration.WithLabelValues(backend, serverAddress, code, errorType).Observe(d.Seconds())
}

func (m *Metrics) UpstreamAttempt(backend, outcome string) {
	m.attempts.WithLabelValues(backend, outcome).Inc()
}

func (m *Metrics) UpstreamRetry(backend, reason string, wait time.Duration) {
	m.retries.WithLabelValues(backend, reason).Inc()
	m.backoff.WithLabelValues(backend).Observe(wait.Seconds())
}

func (m *Metrics) UpstreamRetriesExhausted(backend string) {
	m.retriesExhausted.WithLabelValues(backend).Inc()
}

func (m *Metrics) UpstreamConnection(backend string, reused bool) {
	m.connections.WithLabelValues(backend, strconv.FormatBool(reused)).Inc()
}

func (m *Metrics) UpstreamConnectPhase(backend, phase string, d time.Duration) {
	m.connectDuration.WithLabelValues(backend, phase).Observe(d.Seconds())
}

func (m *Metrics) StreamActive(backend string, delta int) {
	m.streamsActive.WithLabelValues(backend).Add(float64(delta))
}

func (m *Metrics) StreamEvent(backend, api string) {
	m.streamEvents.WithLabelValues(backend, api).Inc()
}

func (m *Metrics) StreamUsageInjected(backend string) { m.usageInjected.WithLabelValues(backend).Inc() }

func (m *Metrics) StreamUsageDropped(backend string) { m.usageDropped.WithLabelValues(backend).Inc() }

func (m *Metrics) StreamUsageMissing(backend string) { m.usageMissing.WithLabelValues(backend).Inc() }

func (m *Metrics) ContentCaptured(signal string, bytes int) {
	m.contentCaptured.WithLabelValues(signal).Inc()
	m.contentBytes.WithLabelValues(signal).Add(float64(bytes))
}

func (m *Metrics) ContentTruncated(signal string) { m.contentTruncated.WithLabelValues(signal).Inc() }
func (m *Metrics) GenAIEvent(event string)        { m.genaiEvents.WithLabelValues(event).Inc() }

func (m *Metrics) DiscoveryPoll(backend, outcome string, d time.Duration) {
	m.polls.WithLabelValues(backend, outcome).Inc()
	m.pollDuration.WithLabelValues(backend).Observe(d.Seconds())
}

func (m *Metrics) DiscoveryModelChange(backend, change string, n int) {
	m.modelChanges.WithLabelValues(backend, change).Add(float64(n))
}

func (m *Metrics) BackendState(backend string, ready, up bool, models int, lastSuccess time.Time) {
	m.backendReady.WithLabelValues(backend).Set(b2f(ready))
	m.backendUp.WithLabelValues(backend).Set(b2f(up))
	m.backendModels.WithLabelValues(backend).Set(float64(models))
	if !lastSuccess.IsZero() {
		m.lastSuccess.WithLabelValues(backend).Set(float64(lastSuccess.Unix()))
	}
}

// ModelPriced creates the series of a priced model's calls without usage at zero, so that an alert on their increase
// sees the first one. The other decisions start with the model's first call: a series for each would be many on a
// backend with hundreds of models, and nothing waits for their first event.
func (m *Metrics) ModelPriced(backend, model string) {
	if m.costs {
		m.costDecisions.WithLabelValues(backend, m.model(model), "no_usage")
	}
}

// AliasTarget sets an alias's availability. The gauge always carries the alias's name: metrics.labels.alias only
// switches the label on the request metrics.
func (m *Metrics) AliasTarget(alias, backend string, available bool) {
	m.aliasAvailable.WithLabelValues(alias, backend).Set(b2f(available))
}

func (m *Metrics) Ready(ready bool)     { m.ready.Set(b2f(ready)) }
func (m *Metrics) ShuttingDown(on bool) { m.shuttingDown.Set(b2f(on)) }
func (m *Metrics) ShutdownCut(n int)    { m.shutdownCut.Add(float64(n)) }

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func (m *Metrics) UISessions(n int)              { m.uiSessions.Set(float64(n)) }
func (m *Metrics) UISessionEnded(reason string)  { m.uiSessionEnds.WithLabelValues(reason).Inc() }
func (m *Metrics) UIRefused(reason string)       { m.uiRefused.WithLabelValues(reason).Inc() }
func (m *Metrics) UIStreams(delta int)           { m.uiStreams.Add(float64(delta)) }
func (m *Metrics) UIStreamRefused(reason string) { m.uiStreamRefuse.WithLabelValues(reason).Inc() }
func (m *Metrics) UIStreamEnded(reason string)   { m.uiStreamEnds.WithLabelValues(reason).Inc() }
func (m *Metrics) UIFrame(d time.Duration)       { m.uiFrame.Observe(d.Seconds()) }
func (m *Metrics) UIRecentRequests(n int)        { m.uiRecent.Set(float64(n)) }
func (m *Metrics) UIPersistPending(n int)        { m.uiPending.Set(float64(n)) }
func (m *Metrics) UIPersistDropped(n int)        { m.uiDropped.Add(float64(n)) }
func (m *Metrics) UIPersistSaved(at time.Time)   { m.uiLastSave.Set(float64(at.Unix())) }
func (m *Metrics) UIRestored(kind, result string, n int) {
	m.uiRestored.WithLabelValues(kind, result).Add(float64(n))
}

func (m *Metrics) UIStreamEvent(event string, bytes int) {
	m.uiStreamEvents.WithLabelValues(event).Inc()
	m.uiStreamBytes.Add(float64(bytes))
}

func (m *Metrics) StoreOpened(driver string, schemaVersion int) {
	m.storeInfo.Reset()
	m.storeInfo.WithLabelValues(driver).Set(1)
	m.storeSchema.Set(float64(schemaVersion))
}

func (m *Metrics) StoreOperation(op, outcome string, d time.Duration) {
	m.storeOps.WithLabelValues(op, outcome).Inc()
	m.storeOpDur.WithLabelValues(op).Observe(d.Seconds())
}

// StoreState counts an outage when the store goes down, and its length when it comes back.
func (m *Metrics) StoreState(s observe.StoreState) {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()
	switch {
	case !s.Up && m.storeDownSince.IsZero():
		m.storeDownSince = s.Since
		m.storeOutages.Inc()
	case s.Up && !m.storeDownSince.IsZero():
		m.storeDown.Add(s.Since.Sub(m.storeDownSince).Seconds())
		m.storeDownSince = time.Time{}
	}
}

func (m *Metrics) StorePinged(_ time.Time, size int64) {
	if size >= 0 {
		m.storeSize.Set(float64(size))
	}
}

func (m *Metrics) StoreRefused(surface string) { m.storeRefused.WithLabelValues(surface).Inc() }

// initClient creates a client's series at zero: its refusals, and its requests and requests in flight on the backends
// it may use and through the aliases it can reach. Under m.clientsMu.
func (m *Metrics) initClient(client string, access config.Access) {
	b := m.bounds
	backends := access.Backends
	if backends == nil {
		backends = b.Backends
	}
	m.known[client] = backends
	for _, api := range b.APIs {
		for _, reason := range observe.RejectionReasons {
			m.rejections.WithLabelValues(m.client(client), api, "", reason)
		}
	}
	for _, backend := range backends {
		m.inflight.WithLabelValues(m.client(client), backend, "")
		for _, api := range b.APIs {
			for _, outcome := range observe.RequestOutcomes {
				m.requests.WithLabelValues(m.client(client), backend, api, "", outcome)
			}
		}
	}
	// An alias's requests can only reach its target's backend, and only the reasons that follow resolution apply. An
	// alias whose target the client may not use is invisible to it.
	for _, a := range b.Aliases {
		if !access.Allows(a.Backend, a.Model) {
			continue
		}
		alias := m.alias(a.Name)
		for _, api := range b.ModelAPIs {
			for _, reason := range aliasReasons {
				m.rejections.WithLabelValues(m.client(client), api, alias, reason)
			}
		}
		m.inflight.WithLabelValues(m.client(client), a.Backend, alias)
		for _, api := range b.InferenceAPIs {
			for _, outcome := range observe.RequestOutcomes {
				m.requests.WithLabelValues(m.client(client), a.Backend, api, alias, outcome)
			}
		}
	}
}

// initLimited creates the series of a client with a spending limit at zero.
func (m *Metrics) initLimited(client string) {
	for _, r := range observe.UncountedReasons {
		m.spendingUncounted.WithLabelValues(m.client(client), r)
	}
}

// ClientsChanged follows the clients in force as admins change them: a new client gets its series at zero, as a
// configured one does at startup, and a deleted client's series go, so /metrics doesn't grow as clients come and go.
// With metrics.labels.client off, every client shares the empty label, and nothing is deleted.
func (m *Metrics) ClientsChanged(set *config.ClientSet) {
	m.clientsMu.Lock()
	defer m.clientsMu.Unlock()
	if m.known == nil {
		return
	}
	now := map[string]bool{}
	for _, c := range set.Clients {
		now[c.Name] = true
		s, _ := set.Settings(c.Name)
		if _, ok := m.known[c.Name]; !ok {
			m.initClient(c.Name, s.Access())
		}
		if s.Spending != nil {
			m.initLimited(c.Name)
		}
	}
	for name := range m.known {
		if now[name] {
			continue
		}
		delete(m.known, name)
		if !m.labels.Client {
			continue
		}
		labels := prometheus.Labels{"aigw_client": name}
		for _, v := range []interface{ DeletePartialMatch(prometheus.Labels) int }{
			m.requests, m.rejections, m.inflight, m.inferenceDuration, m.ttfc, m.tpoc, m.usageIn, m.usageOut,
			m.usageCacheRead, m.usageCacheWrite, m.usageReasoning, m.opInTokens, m.opOutTokens, m.embeddingsDuration,
			m.embeddingsInTok, m.costTotal, m.opCost, m.spendingUncounted,
		} {
			v.DeletePartialMatch(labels)
		}
	}
}

func (m *Metrics) UIAction(action, result string) { m.uiActions.WithLabelValues(action, result).Inc() }

func (m *Metrics) SpendingUncounted(client, reason string) {
	m.spendingUncounted.WithLabelValues(m.client(client), reason).Inc()
}

func (m *Metrics) SpendingUnsaved(clients int) { m.spendingUnsaved.Set(float64(clients)) }

func (m *Metrics) ClientsInForce(source string, n int) {
	m.clientsGauge.WithLabelValues(source).Set(float64(n))
}

func (m *Metrics) ClientsHeldBack(reason string, n int) {
	m.heldBack.WithLabelValues(reason).Set(float64(n))
}
