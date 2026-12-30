// Package api is what the gateway's core knows about APIs: the API-neutral types of an inference call, and the
// interfaces an API module implements. A module has an inbound side (how clients speak the API to aigw) and an
// outbound side (how aigw speaks it to a backend). The core never imports a module; cmd/aigw wires them in. When a
// client's API and the backend's differ, a translator registered for the pair converts between them.
package api

import (
	"encoding/json"
	"net/http"

	"go.opentelemetry.io/otel/attribute"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/sse"
)

// Operation is the kind of GenAI call, as gen_ai.operation.name names it.
type Operation string

// The operations.
const (
	OpChat       Operation = "chat"
	OpEmbeddings Operation = "embeddings"
)

// EndpointKind is what the core does with a route.
type EndpointKind int

// The endpoint kinds.
const (
	// KindInference is routed to a backend.
	KindInference EndpointKind = iota
	// KindModels lists the models the client may use.
	KindModels
	// KindModel shows one model; its path ends in {id...}.
	KindModel
	// KindUnsupported is answered 404 with an explanation, after authentication.
	KindUnsupported
)

// Endpoint is one route an inbound API serves.
type Endpoint struct {
	// Name labels metrics and spans (aigw_api): the API and the endpoint, e.g. openai_chat_completions.
	Name         string
	Method, Path string
	Kind         EndpointKind
	Operation    Operation
	// Op is the module's own name for the endpoint, handed back to it.
	Op string
	// Explanation is what an unsupported endpoint answers.
	Explanation string
	// MediaType is the media type an inference endpoint's request body must have, e.g. application/json, or "" for
	// any. Requiring one that a browser can't send across origins without a preflight is what keeps another site's
	// page from calling aigw through a visitor's browser.
	MediaType string
}

// Usage is a call's token usage in the GenAI conventions' terms: input includes cached tokens, output includes
// reasoning tokens. Each module converts its API's numbers into it.
type Usage = observe.Usage

// Params are a request's parameters, for the GenAI span. Unset ones are nil or empty.
type Params struct {
	Temperature, TopP, FrequencyPenalty, PresencePenalty *float64
	MaxTokens, Seed, ChoiceCount, TopK                   *int64
	StopSequences                                        []string
	ReasoningLevel, PreviousResponseID, OutputType       string
	EncodingFormats                                      []string
}

// Request is a parsed inference request.
type Request struct {
	API      string
	Endpoint Endpoint
	// Model is the model as the client named it, prefix and all.
	Model  string
	Stream bool
	// WantsUsage is set when the client asked for usage in a stream.
	WantsUsage bool
	Params     Params
	// Body is the module's own representation, opaque to the core.
	Body any
	// Raw is the body as the client sent it, for translators, which read it in the client's API.
	Raw []byte
}

// Part is one part of a message in the GenAI conventions' structure.
type Part struct {
	Type      string `json:"type"`
	Content   string `json:"content,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments any    `json:"arguments,omitempty"`
	Response  any    `json:"response,omitempty"`
	MIMEType  string `json:"mime_type,omitempty"`
}

// Message is one message in the GenAI conventions' structure.
type Message struct {
	Role         string `json:"role"`
	Parts        []Part `json:"parts"`
	Name         string `json:"name,omitempty"`
	FinishReason string `json:"finish_reason,omitempty"`
}

// Content is what a call sends, in the conventions' structure, for content capture.
type Content struct {
	System []Part
	Input  []Message
	Tools  []any
}

// Observation is what the outbound side read from the backend's response.
type Observation struct {
	ResponseID, ResponseModel string
	FinishReasons             []string
	// Usage is nil when the backend reported none.
	Usage *Usage
	// Output is set when the observer was asked to capture content.
	Output []Message
	// ErrorMessage is a failure the backend reported inside a successful response (a stream's error event).
	ErrorMessage string
	// ProviderCost is the cost the backend reported itself, or nil when it reported none.
	ProviderCost *ProviderCost
}

// ProviderCost is a cost a backend reported itself, as OpenRouter does in its usage object. It carries no currency:
// the backend's configured currency applies.
type ProviderCost struct {
	// Amount is what the backend charged. Valid is false when the field wasn't a finite number of at least 0.
	Amount float64
	Valid  bool
	// BYOK is set for a call that ran on the user's own provider key: Amount is then the backend's fee alone, and
	// Upstream, when the backend reported it, the provider's own charge.
	BYOK     bool
	Upstream *float64
}

// Cost is what a presenter writes into the usage objects it presents, as the core decided it.
type Cost struct {
	// Amount is the call's cost, in Currency, an ISO 4217 code.
	Amount   float64
	Currency string
	// Local is set when aigw computed the cost from a configured price: it replaces the backend's cost fields. A cost
	// the backend reported keeps them, with the currency added.
	Local bool
	// Unknown is set when the call has no cost aigw can stand behind: a cost field the backend sent is removed.
	Unknown bool
}

// Pricing is a listed model's prices, for clients that estimate costs from the model list: per million tokens, and
// Request per call, all in Currency.
type Pricing struct {
	Input, Output, CacheRead, CacheWrite, Reasoning, Request float64
	Currency                                                 string
}

// ModelInfo is one model as a backend listed it.
type ModelInfo struct {
	ID string
	// API is the API whose model list Raw came from.
	API string
	// Raw is the backend's entry, for rendering in the same API.
	Raw json.RawMessage
}

// ListedModel is a model as a client sees it.
type ListedModel struct {
	// ID is the prefixed ID.
	ID      string
	Backend string
	Info    ModelInfo
	// OwnedBy is the backend's name when owned_by is rewritten, else "".
	OwnedBy string
	// Pricing is set when a configured price applies and the client sees costs. HidePricing is set for a client that
	// doesn't, so that a backend's own prices are removed too.
	Pricing     *Pricing
	HidePricing bool
}

// ErrorKind is a class of error the gateway produces itself; the inbound API renders it.
type ErrorKind string

// The error kinds.
const (
	ErrUnauthenticated ErrorKind = "unauthenticated"
	ErrBadRequest      ErrorKind = "bad_request"
	ErrTooLarge        ErrorKind = "too_large"
	ErrNotFound        ErrorKind = "not_found"
	ErrUnavailable     ErrorKind = "unavailable"
	ErrBadGateway      ErrorKind = "bad_gateway"
	ErrTimeout         ErrorKind = "timeout"
	// ErrMediaType is a request body of a media type the endpoint doesn't take.
	ErrMediaType ErrorKind = "media_type"
	// ErrQuota is a client that has used up what it may spend; ErrForbidden something a client may never do.
	ErrQuota     ErrorKind = "quota"
	ErrForbidden ErrorKind = "forbidden"
)

// Error is an error the gateway produces itself.
type Error struct {
	Kind    ErrorKind
	Status  int
	Message string
	// Code is a machine-readable code, e.g. model_not_found.
	Code string
}

func (e *Error) Error() string { return e.Message }

// Errorf returns an Error of kind with the status the kind has.
func Errorf(kind ErrorKind, code, msg string) *Error {
	status := map[ErrorKind]int{
		ErrUnauthenticated: http.StatusUnauthorized, ErrBadRequest: http.StatusBadRequest,
		ErrTooLarge: http.StatusRequestEntityTooLarge, ErrNotFound: http.StatusNotFound,
		ErrUnavailable: http.StatusServiceUnavailable, ErrBadGateway: http.StatusBadGateway,
		ErrTimeout: http.StatusGatewayTimeout, ErrMediaType: http.StatusUnsupportedMediaType,
		ErrQuota: http.StatusTooManyRequests, ErrForbidden: http.StatusForbidden,
	}[kind]
	return &Error{Kind: kind, Status: status, Message: msg, Code: code}
}

// PresentOptions are how responses are presented to a client.
type PresentOptions struct {
	// ResponseModel replaces the model in responses; "" leaves it as the backend wrote it.
	ResponseModel string
	// ForwardUsage passes the usage chunk aigw asked the backend for, though the client didn't ask.
	ForwardUsage bool
	// HideCosts removes every cost field from the usage objects the client gets, the backend's included.
	HideCosts bool
}

// PresentInfo is what presenting one event did.
type PresentInfo struct {
	// DroppedUsage is set when a usage chunk was held back from a client that didn't ask for it.
	DroppedUsage bool
}

// Presenter turns a backend's response, already in the client's API, into what the client gets.
type Presenter interface {
	// Body presents a whole successful response body.
	Body(body []byte) []byte
	// Event presents one stream event, returning the events to write: none to drop it.
	Event(ev sse.Event) ([]sse.Event, PresentInfo)
	// SetCost sets the cost written into the usage objects presented from now on; nil leaves their cost fields as the
	// backend sent them. The core calls it once a call's usage is known, before presenting the body or event with it.
	SetCost(c *Cost)
}

// Inbound is how clients speak an API to aigw.
type Inbound interface {
	Endpoints() []Endpoint
	// Credential finds the credential where the API carries it.
	Credential(r *http.Request) auth.Credential
	// Parse reads an inference request's body.
	Parse(ep Endpoint, body []byte) (*Request, *Error)
	// WriteError renders an error the gateway produced. challenge is the WWW-Authenticate value for a 401.
	WriteError(w http.ResponseWriter, e *Error, challenge string)
	WriteModels(w http.ResponseWriter, models []ListedModel)
	WriteModel(w http.ResponseWriter, m ListedModel)
	NewPresenter(req *Request, o PresentOptions) Presenter
}

// PrepareOptions are how a request is prepared for a backend.
type PrepareOptions struct {
	// InjectStreamUsage asks the backend for usage in a stream, where the API needs asking.
	InjectStreamUsage bool
}

// EventInfo is what observing one stream event found.
type EventInfo struct {
	// Content is set for an event that carries generated content, for the time to the first chunk.
	Content bool
	// Usage is set for an event that carries usage.
	Usage bool
}

// Observer reads a backend's response: usage, finish reasons, IDs, and the output when capturing.
type Observer interface {
	// Body observes a whole successful response body.
	Body(body []byte)
	// Event observes one stream event.
	Event(ev sse.Event) EventInfo
	Result() Observation
}

// Outbound is how aigw speaks an API to a backend.
type Outbound interface {
	// Provider is the gen_ai.provider.name for calls through this API.
	Provider() string
	// Path is the upstream path for an endpoint, under the backend's base URL.
	Path(ep Endpoint) string
	// ModelsPath is where the backend lists its models, for discovery.
	ModelsPath() string
	ParseModels(body []byte) ([]ModelInfo, error)
	// Prepare builds the upstream body, naming backendModel. It reports whether it asked for usage.
	Prepare(req *Request, backendModel string, o PrepareOptions) (body []byte, injectedUsage bool, err error)
	// Content converts what req sends into the conventions' structure, for content capture.
	Content(req *Request) Content
	NewObserver(req *Request, capture bool) Observer
	// SpanAttributes are the API's own attributes for the GenAI span, e.g. openai.api.type.
	SpanAttributes(req *Request) []attribute.KeyValue
}

// Module is an API: its name and both sides.
type Module interface {
	Name() string
	Inbound() Inbound
	Outbound() Outbound
}

// Translator converts between two APIs: requests from the client's API to the backend's, and responses back. It reads
// a request's Raw body in the client's API and writes one in the backend's, which the backend's module then parses as
// its own; modules' representations stay private to them.
type Translator interface {
	// From is the client's API, To the backend's.
	From() string
	To() string
	// Request converts a request into a request body in To, for the endpoint of To whose Op it names.
	Request(req *Request) (op string, body []byte, err error)
	// Body converts a whole response body in To into From.
	Body(body []byte) ([]byte, error)
	// Events converts one stream event in To into events in From.
	Events(ev sse.Event) ([]sse.Event, error)
}

// Registry holds the modules and translators cmd/aigw wires in.
type Registry struct {
	modules     map[string]Module
	order       []string
	translators map[[2]string]Translator
}

// NewRegistry returns a registry of modules and translators.
func NewRegistry(modules []Module, translators []Translator) *Registry {
	r := &Registry{modules: map[string]Module{}, translators: map[[2]string]Translator{}}
	for _, m := range modules {
		r.modules[m.Name()] = m
		r.order = append(r.order, m.Name())
	}
	for _, t := range translators {
		r.translators[[2]string{t.From(), t.To()}] = t
	}
	return r
}

// Module returns the module for an API.
func (r *Registry) Module(name string) (Module, bool) {
	m, ok := r.modules[name]
	return m, ok
}

// Modules returns the modules in the order they were registered.
func (r *Registry) Modules() []Module {
	out := make([]Module, 0, len(r.order))
	for _, n := range r.order {
		out = append(out, r.modules[n])
	}
	return out
}

// Translator returns the translator from one API to another.
func (r *Registry) Translator(from, to string) (Translator, bool) {
	t, ok := r.translators[[2]string{from, to}]
	return t, ok
}
