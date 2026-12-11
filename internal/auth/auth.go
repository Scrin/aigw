// Package auth checks the credentials requests present: bearer tokens against SHA-256 hashes, Basic-auth passwords
// against argon2id hashes. It doesn't know where an API carries credentials; the API's inbound side finds them and
// hands them over as a Credential, so one token works through every API.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

// The schemes a credential can come in, as metrics label them.
const (
	SchemeBearer = "bearer"
	SchemeBasic  = "basic"
	SchemeNone   = "none"
)

// The results of a check, as metrics label them.
const (
	ResultOK          = "ok"
	ResultMissing     = "missing"
	ResultMalformed   = "malformed"
	ResultUnknown     = "unknown"
	ResultWrongSecret = "wrong_secret"
	ResultUnsupported = "unsupported_scheme"
	ResultAnonymous   = "anonymous"
	// ResultBusy is a password check turned away because too many were already waiting for a slot.
	ResultBusy = "busy"
	// ResultDisabled is a right credential of a client that's disabled; it gets the same answer as an unknown one.
	ResultDisabled = "disabled"
)

// Results lists every result, for metrics that start every series at zero.
var Results = []string{ResultOK, ResultMissing, ResultMalformed, ResultUnknown, ResultWrongSecret, ResultUnsupported, ResultAnonymous, ResultBusy, ResultDisabled}

// RetryAfter is what a client turned away as busy is told to wait, in seconds: a check takes tens of milliseconds,
// so a second lets the queue drain.
const RetryAfter = "1"

// Schemes lists every scheme.
var Schemes = []string{SchemeBearer, SchemeBasic, SchemeNone}

// The realms: the API, /metrics, and the web UI.
const (
	RealmAPI     = "api"
	RealmMetrics = "metrics"
	RealmUI      = "ui"
)

// Credential is what a request presented, as an API's inbound side found it.
type Credential struct {
	// Scheme is bearer or basic, or "" when the request presented nothing.
	Scheme             string
	Token              string
	Username, Password string
	// Malformed is set when a credential was presented but couldn't be read.
	Malformed bool
	// Unsupported is the scheme a request named when aigw doesn't take it.
	Unsupported string
}

// FromAuthorization reads an Authorization header: Bearer or Basic.
func FromAuthorization(h string) Credential {
	h = strings.TrimSpace(h)
	if h == "" {
		return Credential{}
	}
	scheme, rest, _ := strings.Cut(h, " ")
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(scheme) {
	case "bearer":
		if rest == "" {
			return Credential{Scheme: SchemeBearer, Malformed: true}
		}
		return Credential{Scheme: SchemeBearer, Token: rest}
	case "basic":
		raw, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return Credential{Scheme: SchemeBasic, Malformed: true}
		}
		user, pass, ok := strings.Cut(string(raw), ":")
		if !ok || user == "" {
			return Credential{Scheme: SchemeBasic, Malformed: true}
		}
		return Credential{Scheme: SchemeBasic, Username: user, Password: pass}
	default:
		return Credential{Unsupported: scheme}
	}
}

// Outcome is the result of a check.
type Outcome struct {
	// Client is the client's name when Result is ok or anonymous.
	Client string
	Result string
	Scheme string
	// Cache is hit or miss for a Basic-auth check, "" otherwise.
	Cache string
	// Wait is how long a password check queued behind the concurrency bound.
	Wait time.Duration
}

// OK reports whether the request may go on, as a client or as the anonymous one.
func (o Outcome) OK() bool { return o.Result == ResultOK || o.Result == ResultAnonymous }

// Identity is one client's credentials.
type Identity struct {
	Name        string
	TokenHashes []string
	Basic       *config.Basic
	// Disabled refuses the client's credentials, as ResultDisabled.
	Disabled bool
}

// Options configure an Authenticator.
type Options struct {
	Realm      string
	Identities []Identity
	// Anonymous is the client requests without credentials act as, or "".
	Anonymous string
	// Open lets every request through, for metrics.auth: none.
	Open        bool
	CacheTTL    time.Duration
	CacheSize   int
	Concurrency int
	// Queue bounds the checks waiting for a slot; one more is turned away as ResultBusy.
	Queue    int
	Observer observe.Auth
	Clock    clock.Clock
}

// Authenticator checks credentials for one realm. Its identities can be swapped at runtime (SetIdentities): a
// request checks against the table in force when it arrives.
type Authenticator struct {
	realm     string
	t         atomic.Pointer[table]
	anonymous string
	open      bool
	cache     *cache
	sem       chan struct{}
	queue     int64
	waiting   atomic.Int64
	obs       observe.Auth
	clk       clock.Clock
}

// table is one set of identities, immutable once built.
type table struct {
	tokens map[[32]byte]ident
	users  map[string]user
	// dummy is a hash of the users' cost, checked for an unknown user so it takes as long as a known one.
	dummy *Hash
}

type ident struct {
	client   string
	disabled bool
}

type user struct {
	client   string
	hash     *Hash
	disabled bool
}

// buildTable parses identities' hashes into a table. An identity with a hash that doesn't parse is left out whole, so
// its credentials fail closed, and the error names it; the others are in the table regardless.
func buildTable(ids []Identity) (*table, error) {
	t := &table{tokens: map[[32]byte]ident{}, users: map[string]user{}}
	var errs []error
	for _, id := range ids {
		sums := make([][32]byte, 0, len(id.TokenHashes))
		var bad error
		for _, h := range id.TokenHashes {
			sum, err := ParseTokenHash(h)
			if err != nil {
				bad = err
				break
			}
			sums = append(sums, sum)
		}
		var hash *Hash
		if bad == nil && id.Basic != nil {
			hash, bad = ParseHash(id.Basic.PasswordHash)
		}
		if bad != nil {
			errs = append(errs, fmt.Errorf("client %s, left out: %w", id.Name, bad))
			continue
		}
		for _, sum := range sums {
			t.tokens[sum] = ident{client: id.Name, disabled: id.Disabled}
		}
		if hash != nil {
			t.users[id.Basic.Username] = user{client: id.Name, hash: hash, disabled: id.Disabled}
			if t.dummy == nil {
				t.dummy = hash.dummy()
			}
		}
	}
	return t, errors.Join(errs...)
}

// SetIdentities puts a new set of identities in force at once, for the requests that arrive from now on. One whose
// hash doesn't parse is left out (its credentials refused) and named in the error, and the rest are in force anyway:
// an older table, with credentials since revoked, never stays in force because of one bad identity.
func (a *Authenticator) SetIdentities(ids []Identity) error {
	t, err := buildTable(ids)
	a.t.Store(t)
	return err
}

// DropCached forgets the cached password checks of clients, as when their credentials change or they're disabled or
// deleted: their next request is checked again, so a revoked password stops working at once.
func (a *Authenticator) DropCached(clients ...string) {
	if a.cache != nil && len(clients) > 0 {
		a.cache.dropClients(clients)
	}
}

// HashPassword hashes a password with argon2id, as aigw hash does, under the same concurrency bound as password
// checks, so hashing can't take more memory than checking can.
func (a *Authenticator) HashPassword(ctx context.Context, password string) (string, error) {
	select {
	case a.sem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-a.sem }()
	return HashPassword(password)
}

// New builds an Authenticator. Hashes are parsed here, so a bad one fails at startup.
func New(o Options) (*Authenticator, error) {
	if o.Observer == nil {
		o.Observer = observe.Nop{}
	}
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Concurrency <= 0 {
		// The CPUs aigw may use, which follows a container's CPU limit, unlike NumCPU: each check holds argon2id's
		// memory (19 MiB with aigw hash's parameters) while it runs.
		o.Concurrency = runtime.GOMAXPROCS(0)
	}
	a := &Authenticator{
		realm: o.Realm, anonymous: o.Anonymous, open: o.Open,
		sem: make(chan struct{}, o.Concurrency), queue: int64(o.Queue), obs: o.Observer, clk: o.Clock,
	}
	if o.CacheTTL > 0 && o.CacheSize > 0 {
		a.cache = newCache(o.CacheSize, o.CacheTTL, o.Clock, o.Observer)
	}
	// At startup a bad hash stops aigw: the config's validation has already refused it, so this is a second line.
	if err := a.SetIdentities(o.Identities); err != nil {
		return nil, err
	}
	return a, nil
}

// Check checks a credential and reports the outcome to the observer.
func (a *Authenticator) Check(ctx context.Context, c Credential) Outcome {
	o := a.check(ctx, c)
	a.obs.AuthAttempt(a.realm, o.Scheme, o.Result)
	return o
}

func (a *Authenticator) check(ctx context.Context, c Credential) Outcome {
	if a.open {
		return Outcome{Result: ResultOK, Scheme: SchemeNone}
	}
	switch {
	case c.Unsupported != "":
		return Outcome{Result: ResultUnsupported, Scheme: SchemeNone}
	case c.Scheme == "":
		if a.anonymous != "" {
			return Outcome{Client: a.anonymous, Result: ResultAnonymous, Scheme: SchemeNone}
		}
		return Outcome{Result: ResultMissing, Scheme: SchemeNone}
	case c.Malformed:
		return Outcome{Result: ResultMalformed, Scheme: c.Scheme}
	case c.Scheme == SchemeBearer:
		if id, ok := a.t.Load().tokens[sha256.Sum256([]byte(c.Token))]; ok {
			if id.disabled {
				return Outcome{Result: ResultDisabled, Scheme: SchemeBearer}
			}
			return Outcome{Client: id.client, Result: ResultOK, Scheme: SchemeBearer}
		}
		return Outcome{Result: ResultUnknown, Scheme: SchemeBearer}
	default:
		return a.checkBasic(ctx, c)
	}
}

func (a *Authenticator) checkBasic(ctx context.Context, c Credential) Outcome {
	o := Outcome{Scheme: SchemeBasic}
	key := sha256.Sum256([]byte(c.Username + "\x00" + c.Password))
	if a.cache != nil {
		if client, ok := a.cache.get(key); ok {
			o.Client, o.Result, o.Cache = client, ResultOK, "hit"
			return o
		}
		o.Cache = "miss"
	}
	t := a.t.Load()
	u, known := t.users[c.Username]
	h := u.hash
	if !known {
		// Check against a hash of the same cost anyway, so a missing user takes as long as a wrong password.
		h = t.dummy
	}
	if h == nil {
		o.Result = ResultUnknown
		return o
	}
	start := a.clk.Now()
	select {
	case a.sem <- struct{}{}:
	default:
		// No slot free: wait, unless too many already do.
		if a.waiting.Add(1) > a.queue {
			a.waiting.Add(-1)
			o.Result = ResultBusy
			return o
		}
		a.obs.PasswordChecksWaiting(1)
		select {
		case a.sem <- struct{}{}:
			a.waiting.Add(-1)
			a.obs.PasswordChecksWaiting(-1)
		case <-ctx.Done():
			a.waiting.Add(-1)
			a.obs.PasswordChecksWaiting(-1)
			o.Result = ResultWrongSecret
			return o
		}
	}
	o.Wait = a.clk.Now().Sub(start)
	a.obs.PasswordCheckWait(o.Wait)
	checkStart := time.Now()
	match := h.Verify(c.Password)
	<-a.sem
	result := ResultWrongSecret
	switch {
	case !known:
		result = ResultUnknown
	case match && u.disabled:
		result = ResultDisabled
	case match:
		result = ResultOK
	}
	a.obs.PasswordCheck(time.Since(checkStart), result)
	o.Result = result
	if result == ResultOK {
		o.Client = u.client
		if a.cache != nil {
			a.cache.put(key, u.client)
		}
	}
	return o
}

// constantEqual compares two byte slices in constant time.
func constantEqual(a, b []byte) bool { return subtle.ConstantTimeCompare(a, b) == 1 }

// ForAPI builds the API realm's Authenticator from the configured clients.
func ForAPI(cfg *config.Config, obs observe.Auth, clk clock.Clock) (*Authenticator, error) {
	ids := make([]Identity, 0, len(cfg.Clients))
	for _, c := range cfg.Clients {
		ids = append(ids, Identity{Name: c.Name, TokenHashes: c.BearerTokenHashes, Basic: c.Basic})
	}
	return New(Options{
		Realm: RealmAPI, Identities: ids, Anonymous: cfg.AnonymousClient(),
		CacheTTL: cfg.Auth.Cache.TTL.D(), CacheSize: cfg.Auth.Cache.MaxEntries, Concurrency: cfg.Auth.PasswordCheckConcurrency,
		Queue:    cfg.Auth.PasswordCheckQueue,
		Observer: obs, Clock: clk,
	})
}

// ForUI builds the web UI realm's Authenticator from the UI users, or an open one with ui.auth: none. UI users are
// their own realm: an API client's token doesn't open the UI, nor a UI password the API.
func ForUI(cfg *config.Config, obs observe.Auth, clk clock.Clock) (*Authenticator, error) {
	a := cfg.UI.Auth
	ids := make([]Identity, 0, len(a.Users))
	for _, u := range a.Users {
		ids = append(ids, Identity{Name: u.Name, TokenHashes: u.BearerTokenHashes, Basic: u.Basic})
	}
	return New(Options{
		Realm: RealmUI, Open: a.None, Identities: ids,
		CacheTTL: cfg.Auth.Cache.TTL.D(), CacheSize: cfg.Auth.Cache.MaxEntries, Concurrency: cfg.Auth.PasswordCheckConcurrency,
		Queue:    cfg.Auth.PasswordCheckQueue,
		Observer: obs, Clock: clk,
	})
}

// MetricsClient is the name the /metrics credential checks under.
const MetricsClient = "metrics"

// ForMetrics builds the /metrics realm's Authenticator: its own credential, or open with metrics.auth: none.
func ForMetrics(cfg *config.Config, obs observe.Auth, clk clock.Clock) (*Authenticator, error) {
	m := cfg.Metrics.Auth
	return New(Options{
		Realm: RealmMetrics, Open: m.None,
		Identities: []Identity{{Name: MetricsClient, TokenHashes: m.BearerTokenHashes, Basic: m.Basic}},
		CacheTTL:   cfg.Auth.Cache.TTL.D(), CacheSize: cfg.Auth.Cache.MaxEntries, Concurrency: cfg.Auth.PasswordCheckConcurrency,
		Queue:    cfg.Auth.PasswordCheckQueue,
		Observer: obs, Clock: clk,
	})
}
