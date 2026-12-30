package observe

import "time"

// Tee sends every event to two observers: the metrics and the web UI's live view.
type Tee struct{ A, B All }

var _ All = Tee{}

func (t Tee) AuthAttempt(realm, scheme, result string) {
	t.A.AuthAttempt(realm, scheme, result)
	t.B.AuthAttempt(realm, scheme, result)
}

func (t Tee) AuthCacheLookup(hit bool) { t.A.AuthCacheLookup(hit); t.B.AuthCacheLookup(hit) }

func (t Tee) AuthCacheEntries(n int) { t.A.AuthCacheEntries(n); t.B.AuthCacheEntries(n) }

func (t Tee) AuthCacheEviction(reason string) {
	t.A.AuthCacheEviction(reason)
	t.B.AuthCacheEviction(reason)
}

func (t Tee) PasswordCheck(d time.Duration, result string) {
	t.A.PasswordCheck(d, result)
	t.B.PasswordCheck(d, result)
}

func (t Tee) PasswordChecksWaiting(delta int) {
	t.A.PasswordChecksWaiting(delta)
	t.B.PasswordChecksWaiting(delta)
}

func (t Tee) PasswordCheckWait(d time.Duration) { t.A.PasswordCheckWait(d); t.B.PasswordCheckWait(d) }

func (t Tee) TraceSampled(decision, parent string) {
	t.A.TraceSampled(decision, parent)
	t.B.TraceSampled(decision, parent)
}

func (t Tee) TelemetryExport(signal, outcome string, items int, d time.Duration) {
	t.A.TelemetryExport(signal, outcome, items, d)
	t.B.TelemetryExport(signal, outcome, items, d)
}

func (t Tee) TelemetryDropped(signal string, n int) {
	t.A.TelemetryDropped(signal, n)
	t.B.TelemetryDropped(signal, n)
}

func (t Tee) TelemetryQueue(signal string, n int) {
	t.A.TelemetryQueue(signal, n)
	t.B.TelemetryQueue(signal, n)
}

func (t Tee) HTTPRequest(method, route string, status int, d time.Duration, requestBytes, responseBytes int64) {
	t.A.HTTPRequest(method, route, status, d, requestBytes, responseBytes)
	t.B.HTTPRequest(method, route, status, d, requestBytes, responseBytes)
}

func (t Tee) HTTPActive(route string, delta int) {
	t.A.HTTPActive(route, delta)
	t.B.HTTPActive(route, delta)
}

func (t Tee) CORS(kind, result string) { t.A.CORS(kind, result); t.B.CORS(kind, result) }

func (t Tee) AuthSuperseded() { t.A.AuthSuperseded(); t.B.AuthSuperseded() }

func (t Tee) RequestRejected(client, api, reason, alias string) {
	t.A.RequestRejected(client, api, reason, alias)
	t.B.RequestRejected(client, api, reason, alias)
}

func (t Tee) RequestStarted(client, backend, alias string) {
	t.A.RequestStarted(client, backend, alias)
	t.B.RequestStarted(client, backend, alias)
}

func (t Tee) RequestFinished(client, backend, api, outcome, alias string) {
	t.A.RequestFinished(client, backend, api, outcome, alias)
	t.B.RequestFinished(client, backend, api, outcome, alias)
}

func (t Tee) Inference(i Inference)  { t.A.Inference(i); t.B.Inference(i) }
func (t Tee) Embeddings(i Inference) { t.A.Embeddings(i); t.B.Embeddings(i) }

func (t Tee) OutputChunkGap(l GenAILabels, d time.Duration) {
	t.A.OutputChunkGap(l, d)
	t.B.OutputChunkGap(l, d)
}

func (t Tee) Cost(l GenAILabels, currency, source string, amount float64) {
	t.A.Cost(l, currency, source, amount)
	t.B.Cost(l, currency, source, amount)
}

func (t Tee) CostDecision(backend, model, decision string) {
	t.A.CostDecision(backend, model, decision)
	t.B.CostDecision(backend, model, decision)
}

func (t Tee) CostClamped(backend string) { t.A.CostClamped(backend); t.B.CostClamped(backend) }

func (t Tee) HTTPClientRequest(backend, serverAddress string, status int, errorType string, d time.Duration) {
	t.A.HTTPClientRequest(backend, serverAddress, status, errorType, d)
	t.B.HTTPClientRequest(backend, serverAddress, status, errorType, d)
}

func (t Tee) UpstreamAttempt(backend, outcome string) {
	t.A.UpstreamAttempt(backend, outcome)
	t.B.UpstreamAttempt(backend, outcome)
}

func (t Tee) UpstreamRetry(backend, reason string, wait time.Duration) {
	t.A.UpstreamRetry(backend, reason, wait)
	t.B.UpstreamRetry(backend, reason, wait)
}

func (t Tee) UpstreamRetriesExhausted(backend string) {
	t.A.UpstreamRetriesExhausted(backend)
	t.B.UpstreamRetriesExhausted(backend)
}

func (t Tee) UpstreamConnection(backend string, reused bool) {
	t.A.UpstreamConnection(backend, reused)
	t.B.UpstreamConnection(backend, reused)
}

func (t Tee) UpstreamConnectPhase(backend, phase string, d time.Duration) {
	t.A.UpstreamConnectPhase(backend, phase, d)
	t.B.UpstreamConnectPhase(backend, phase, d)
}

func (t Tee) StreamActive(backend string, delta int) {
	t.A.StreamActive(backend, delta)
	t.B.StreamActive(backend, delta)
}

func (t Tee) StreamEvent(backend, api string) {
	t.A.StreamEvent(backend, api)
	t.B.StreamEvent(backend, api)
}

func (t Tee) StreamUsageInjected(backend string) {
	t.A.StreamUsageInjected(backend)
	t.B.StreamUsageInjected(backend)
}

func (t Tee) StreamUsageDropped(backend string) {
	t.A.StreamUsageDropped(backend)
	t.B.StreamUsageDropped(backend)
}

func (t Tee) StreamUsageMissing(backend string) {
	t.A.StreamUsageMissing(backend)
	t.B.StreamUsageMissing(backend)
}

func (t Tee) ContentCaptured(signal string, bytes int) {
	t.A.ContentCaptured(signal, bytes)
	t.B.ContentCaptured(signal, bytes)
}

func (t Tee) ContentTruncated(signal string) {
	t.A.ContentTruncated(signal)
	t.B.ContentTruncated(signal)
}
func (t Tee) GenAIEvent(event string) { t.A.GenAIEvent(event); t.B.GenAIEvent(event) }

func (t Tee) DiscoveryPoll(backend, outcome string, d time.Duration) {
	t.A.DiscoveryPoll(backend, outcome, d)
	t.B.DiscoveryPoll(backend, outcome, d)
}

func (t Tee) DiscoveryModelChange(backend, change string, n int) {
	t.A.DiscoveryModelChange(backend, change, n)
	t.B.DiscoveryModelChange(backend, change, n)
}

func (t Tee) BackendState(backend string, ready, up bool, models int, lastSuccess time.Time) {
	t.A.BackendState(backend, ready, up, models, lastSuccess)
	t.B.BackendState(backend, ready, up, models, lastSuccess)
}

func (t Tee) ModelPriced(backend, model string) {
	t.A.ModelPriced(backend, model)
	t.B.ModelPriced(backend, model)
}

func (t Tee) AliasTarget(alias, backend string, available bool) {
	t.A.AliasTarget(alias, backend, available)
	t.B.AliasTarget(alias, backend, available)
}

func (t Tee) Ready(ready bool)     { t.A.Ready(ready); t.B.Ready(ready) }
func (t Tee) ShuttingDown(on bool) { t.A.ShuttingDown(on); t.B.ShuttingDown(on) }
func (t Tee) ShutdownCut(n int)    { t.A.ShutdownCut(n); t.B.ShutdownCut(n) }

func (t Tee) UISessions(n int)             { t.A.UISessions(n); t.B.UISessions(n) }
func (t Tee) UISessionEnded(reason string) { t.A.UISessionEnded(reason); t.B.UISessionEnded(reason) }
func (t Tee) UIRefused(reason string)      { t.A.UIRefused(reason); t.B.UIRefused(reason) }
func (t Tee) UIStreams(delta int)          { t.A.UIStreams(delta); t.B.UIStreams(delta) }
func (t Tee) UIStreamRefused(reason string) {
	t.A.UIStreamRefused(reason)
	t.B.UIStreamRefused(reason)
}
func (t Tee) UIStreamEnded(reason string) { t.A.UIStreamEnded(reason); t.B.UIStreamEnded(reason) }
func (t Tee) UIStreamEvent(event string, bytes int) {
	t.A.UIStreamEvent(event, bytes)
	t.B.UIStreamEvent(event, bytes)
}
func (t Tee) UIFrame(d time.Duration) { t.A.UIFrame(d); t.B.UIFrame(d) }
func (t Tee) UIRecentRequests(n int)  { t.A.UIRecentRequests(n); t.B.UIRecentRequests(n) }

func (t Tee) StoreOpened(driver string, schemaVersion int) {
	t.A.StoreOpened(driver, schemaVersion)
	t.B.StoreOpened(driver, schemaVersion)
}

func (t Tee) StoreOperation(op, outcome string, d time.Duration) {
	t.A.StoreOperation(op, outcome, d)
	t.B.StoreOperation(op, outcome, d)
}

func (t Tee) StoreState(s StoreState) { t.A.StoreState(s); t.B.StoreState(s) }

func (t Tee) StorePinged(at time.Time, size int64) {
	t.A.StorePinged(at, size)
	t.B.StorePinged(at, size)
}

func (t Tee) StoreRefused(surface string) { t.A.StoreRefused(surface); t.B.StoreRefused(surface) }

func (t Tee) UIPersistPending(n int) { t.A.UIPersistPending(n); t.B.UIPersistPending(n) }

func (t Tee) UIPersistDropped(n int) { t.A.UIPersistDropped(n); t.B.UIPersistDropped(n) }

func (t Tee) UIPersistSaved(at time.Time) { t.A.UIPersistSaved(at); t.B.UIPersistSaved(at) }

func (t Tee) UIRestored(kind, result string, n int) {
	t.A.UIRestored(kind, result, n)
	t.B.UIRestored(kind, result, n)
}

func (t Tee) UIAction(action, result string) {
	t.A.UIAction(action, result)
	t.B.UIAction(action, result)
}

func (t Tee) ClientsInForce(source string, n int) {
	t.A.ClientsInForce(source, n)
	t.B.ClientsInForce(source, n)
}

func (t Tee) ClientsHeldBack(reason string, n int) {
	t.A.ClientsHeldBack(reason, n)
	t.B.ClientsHeldBack(reason, n)
}

func (t Tee) SpendingUncounted(client, reason string) {
	t.A.SpendingUncounted(client, reason)
	t.B.SpendingUncounted(client, reason)
}

func (t Tee) SpendingUnsaved(clients int) { t.A.SpendingUnsaved(clients); t.B.SpendingUnsaved(clients) }
