// Package clients is the clients aigw knows: the config file's and, with store.clients, those made in the web UI. The
// directory merges and validates them, publishes the set in force as one immutable value (the gateway and auth read
// it, never the store), and applies admins' edits one at a time: each is validated with the rules the file's clients
// follow, written to the store with its audit entry, and only then published. A store client that doesn't fit the
// file is held back, never repaired: fail closed.
package clients

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/store"
)

// Why a store client is held back.
const (
	HeldFileDefines = "file_defines"
	HeldInvalid     = "invalid"
)

// The kinds of error an edit ends in, as aigw_ui_actions_total's results name them.
const (
	KindInvalid    = "invalid"
	KindConflict   = "conflict"
	KindNotFound   = "not_found"
	KindStoreError = "store_error"
)

// Error is an edit refused or failed: its kind, and what to tell the admin.
type Error struct {
	Kind string
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

func fail(kind, format string, args ...any) *Error {
	return &Error{Kind: kind, Err: fmt.Errorf(format, args...)}
}

// Observer is told the clients in force and the admins' actions.
type Observer interface {
	observe.Clients
	UIAction(action, result string)
}

// Options are what a directory needs.
type Options struct {
	Config *config.Config
	// Store keeps the clients made in the web UI and the audit; nil without a store.
	Store store.Clients
	// Editable lets admins make clients (store.clients); without it, only the file's are known, and the store's
	// clients aren't loaded.
	Editable bool
	Clock    clock.Clock
	Log      *slog.Logger
	Observer Observer
	// HashPassword hashes a password as aigw hash does, under the password-check bound.
	HashPassword func(ctx context.Context, password string) (string, error)
	// OnChange is told the set in force and every entry after every change, and which clients changed: their
	// cached checks go.
	OnChange func(set *config.ClientSet, entries []Entry, changed []string)
}

// Entry is one client as the directory knows it: in force, or held back.
type Entry struct {
	Name   string
	Source string
	// Client is the client as auth and the gateway see it.
	Client config.Client
	// Kept is the store's record, for a store client.
	Kept *store.Client
	// HeldBack says why a store client isn't loaded ("" when it is); Why says it in words, for admins.
	HeldBack, Why string
}

// Directory is the clients aigw knows.
type Directory struct {
	o   Options
	cfg *config.Config
	log *slog.Logger
	obs Observer
	clk clock.Clock

	// mu keeps to one edit at a time, and guards kept and revision.
	mu       sync.Mutex
	kept     map[string]store.Client
	revision int64

	set     atomic.Pointer[config.ClientSet]
	entries atomic.Pointer[[]Entry]
}

type nopObserver struct{ observe.Nop }

// New builds the directory: the file's clients, and the store's, loaded, merged and published.
func New(ctx context.Context, o Options) (*Directory, error) {
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Observer == nil {
		o.Observer = nopObserver{}
	}
	d := &Directory{o: o, cfg: o.Config, log: logging.Or(o.Log), obs: o.Observer, clk: o.Clock, kept: map[string]store.Client{}}
	if o.Store != nil && o.Editable {
		if err := d.load(ctx); err != nil {
			return nil, err
		}
	}
	if o.Store != nil {
		d.prune(ctx)
	}
	d.mu.Lock()
	d.publish(nil)
	d.warnHeld()
	d.mu.Unlock()
	return d, nil
}

// load reads the store's clients. Under d.mu or before the directory is shared.
func (d *Directory) load(ctx context.Context) error {
	list, rev, err := d.o.Store.List(ctx)
	if err != nil {
		return err
	}
	d.kept = map[string]store.Client{}
	for _, c := range list {
		d.kept[c.Name] = c
	}
	d.revision = rev
	return nil
}

// Reload reads the store again when its clients changed since this aigw last read or wrote them, and publishes them:
// after the store was down, aigw never serves from a set older than the store's.
func (d *Directory) Reload(ctx context.Context) error {
	if d.o.Store == nil || !d.o.Editable {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	rev, err := d.o.Store.Revision(ctx)
	if err != nil {
		return err
	}
	if rev == d.revision {
		return nil
	}
	old := d.kept
	if err := d.load(ctx); err != nil {
		return err
	}
	var changed []string
	for name := range old {
		changed = append(changed, name)
	}
	for name := range d.kept {
		changed = append(changed, name)
	}
	d.publish(changed)
	d.warnHeld()
	d.log.Info("clients reloaded from the store", "revision", rev)
	return nil
}

// Set is the set in force.
func (d *Directory) Set() *config.ClientSet { return d.set.Load() }

// Entries are every client, held back ones included: the file's first, then the store's by name.
func (d *Directory) Entries() []Entry { return *d.entries.Load() }

// Enabled reports whether clients can be made in the web UI.
func (d *Directory) Enabled() bool { return d.o.Store != nil && d.o.Editable }

// toConfig is a store client as the config has clients.
func toConfig(k store.Client) config.Client {
	c := config.Client{Name: k.Name, Backends: k.Backends}
	if k.ModelsInclude != nil || k.ModelsExclude != nil {
		c.Models = &config.ModelFilter{Include: k.ModelsInclude, Exclude: k.ModelsExclude}
	}
	for _, t := range k.Tokens {
		c.BearerTokenHashes = append(c.BearerTokenHashes, t.Hash)
	}
	if k.Basic != nil {
		c.Basic = &config.Basic{Username: k.Basic.Username, PasswordHash: k.Basic.PasswordHash}
	}
	if k.MaxRequestBody != nil {
		b := config.ByteSize(*k.MaxRequestBody)
		c.MaxRequestBody = &b
	}
	if k.ForwardUsage != "" {
		c.Streaming = &config.ClientStreaming{ForwardUsage: k.ForwardUsage}
	}
	if k.SeesCosts != nil {
		v := *k.SeesCosts
		c.Costs = &config.ClientCosts{Responses: &v}
	}
	if k.Spending != nil {
		c.Limits = &config.ClientLimits{Spending: k.Spending.Clone()}
	}
	return c
}

// build merges the file's clients and the store's into the set in force and every entry. Under d.mu.
func (d *Directory) build() (*config.ClientSet, []Entry) {
	var list []config.Client
	var entries []Entry
	source, disabled := map[string]string{}, map[string]bool{}
	fileNames := map[string]bool{}
	tokens, users := map[string]string{}, map[string]string{}
	for _, c := range d.cfg.Clients {
		list = append(list, c)
		entries = append(entries, Entry{Name: c.Name, Source: config.SourceFile, Client: c})
		source[c.Name], fileNames[c.Name] = config.SourceFile, true
		for _, h := range c.BearerTokenHashes {
			tokens[h] = c.Name
		}
		if c.Basic != nil {
			users[c.Basic.Username] = c.Name
		}
	}
	names := make([]string, 0, len(d.kept))
	for n := range d.kept {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		k := d.kept[n]
		c := toConfig(k)
		e := Entry{Name: n, Source: config.SourceStore, Client: c, Kept: &k}
		switch err := d.cfg.CheckStoreClient(&c); {
		case fileNames[n]:
			e.HeldBack, e.Why = HeldFileDefines, fmt.Sprintf("the config file defines a client named %s, and the file's is in force: remove it there and restart to bring this one in, or delete this one", n)
		case err != nil:
			e.HeldBack, e.Why = HeldInvalid, err.Error()
		case sharesCredentials(c, tokens, users, ""):
			e.HeldBack, e.Why = HeldInvalid, "a token or username of another client in force"
		}
		entries = append(entries, e)
		if e.HeldBack != "" {
			continue
		}
		list = append(list, c)
		source[n] = config.SourceStore
		disabled[n] = !k.Enabled
		for _, h := range c.BearerTokenHashes {
			tokens[h] = n
		}
		if c.Basic != nil {
			users[c.Basic.Username] = n
		}
	}
	return d.cfg.NewClientSet(list, source, disabled), entries
}

// sharesCredentials reports whether c uses a token hash or a username another client uses, but the one named except.
func sharesCredentials(c config.Client, tokens, users map[string]string, except string) bool {
	for _, h := range c.BearerTokenHashes {
		if other, ok := tokens[h]; ok && other != c.Name && other != except {
			return true
		}
	}
	if c.Basic != nil {
		if other, ok := users[c.Basic.Username]; ok && other != c.Name && other != except {
			return true
		}
	}
	return false
}

// publish builds and puts the set in force, reports it, and tells who follows. Under d.mu.
func (d *Directory) publish(changed []string) {
	set, entries := d.build()
	d.set.Store(set)
	d.entries.Store(&entries)
	counts := map[string]int{}
	held := map[string]int{}
	for _, e := range entries {
		if e.HeldBack != "" {
			held[e.HeldBack]++
			continue
		}
		counts[e.Source]++
	}
	for _, src := range observe.ClientSources {
		d.obs.ClientsInForce(src, counts[src])
	}
	if d.Enabled() {
		for _, r := range observe.HeldBackReasons {
			d.obs.ClientsHeldBack(r, held[r])
		}
	}
	if d.o.OnChange != nil {
		d.o.OnChange(set, entries, changed)
	}
}

// warnHeld logs each client in the store that's held back, as it's loaded: an admin should fix or delete it.
func (d *Directory) warnHeld() {
	for _, e := range d.Entries() {
		if e.HeldBack != "" {
			d.log.Warn("a client in the store is held back", "client", e.Name, "reason", e.HeldBack, "why", e.Why)
		}
	}
}

// prune deletes the audit's entries past store.clients.audit_max_age.
func (d *Directory) prune(ctx context.Context) {
	if _, err := d.o.Store.PruneAudit(ctx, d.clk.Now().Add(-d.cfg.Store.Clients.AuditMaxAge.D())); err != nil {
		d.log.Warn("pruning the clients' audit failed", "err", err)
	}
}

// Generate makes a fresh credential, as aigw token does for a token and of the same strength for a password: nothing
// of it is kept.
func Generate(kind string) (string, error) {
	switch kind {
	case "token":
		tok, _, err := auth.NewToken()
		return tok, err
	case "password":
		var b [32]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		return base64.RawURLEncoding.EncodeToString(b[:]), nil
	}
	return "", fail(KindInvalid, "kind: want token or password, not %q", kind)
}

// Export is a client made in the web UI as YAML for the config file's clients list, with its credentials' hashes:
// the way to move it into the file. Only the store's clients: a file client's entry is in the file already, and the
// web UI never hands out its hashes (a held-back move into the store exports its own, not the file's). As it hands
// out hashes, an export is written to the audit before it's answered, and refused if it can't be.
func (d *Directory) Export(ctx context.Context, a Actor, name string) (string, error) {
	var y string
	err := d.edit(ctx, a, "client_export", name, func(entry store.AuditEntry, detail *audit) error {
		if _, err := d.current(name); err != nil {
			return err
		}
		out, err := exportYAML(d.entry(name).Client)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(detail)
		entry.Detail = string(b)
		if err := d.o.Store.Record(ctx, entry); err != nil {
			return err
		}
		y = out
		return nil
	})
	return y, err
}

// exportYAML writes a client as one entry of the config file's clients list.
func exportYAML(c config.Client) (string, error) {
	type basic struct {
		Username     string `yaml:"username"`
		PasswordHash string `yaml:"password_hash"`
	}
	type streaming struct {
		ForwardUsage string `yaml:"forward_usage"`
	}
	type costs struct {
		Responses bool `yaml:"responses"`
	}
	type models struct {
		Include []string `yaml:"include,omitempty"`
		Exclude []string `yaml:"exclude,omitempty"`
	}
	type out struct {
		Name              string     `yaml:"name"`
		BearerTokenHashes []string   `yaml:"bearer_token_hashes,omitempty"`
		Basic             *basic     `yaml:"basic,omitempty"`
		Backends          []string   `yaml:"backends,omitempty"`
		Models            *models    `yaml:"models,omitempty"`
		MaxRequestBody    string     `yaml:"max_request_body,omitempty"`
		Streaming         *streaming `yaml:"streaming,omitempty"`
		Costs             *costs     `yaml:"costs,omitempty"`

		Limits *config.ClientLimits `yaml:"limits,omitempty"`
	}
	o := out{Name: c.Name, BearerTokenHashes: c.BearerTokenHashes, Backends: c.Backends, Limits: c.Limits}
	if c.Models != nil {
		o.Models = &models{Include: c.Models.Include, Exclude: c.Models.Exclude}
	}
	if c.Basic != nil {
		o.Basic = &basic{c.Basic.Username, c.Basic.PasswordHash}
	}
	if c.MaxRequestBody != nil {
		o.MaxRequestBody = c.MaxRequestBody.String()
	}
	if c.Streaming != nil {
		o.Streaming = &streaming{c.Streaming.ForwardUsage}
	}
	if c.Costs != nil && c.Costs.Responses != nil {
		o.Costs = &costs{*c.Costs.Responses}
	}
	b, err := yaml.Marshal([]out{o})
	return string(b), err
}

// Actor is who makes a change: a UI user, how they were recognised (session or header), and from where.
type Actor struct {
	User, Via, ClientAddress string
}

// Input is a client's fields as an admin sets them. On an update, only the fields Set names change; on a create,
// the others take their defaults (enabled, every backend, the global settings).
type Input struct {
	Set         []string
	Description string
	Enabled     bool
	// Backends are the backends it may use; nil is every one.
	Backends []string
	// Models are the models it may use, include and exclude set together; nil is every model.
	Models *config.ModelFilter
	// MaxRequestBody and SeesCosts are nil to inherit the global setting; ForwardUsage "" to inherit.
	MaxRequestBody *int64
	ForwardUsage   string
	SeesCosts      *bool
	// Limits are what bounds its use; nil is no limit.
	Limits *config.ClientLimits
}

func (in Input) has(field string) bool { return slices.Contains(in.Set, field) }

// The fields an Input can set.
var Fields = []string{"description", "enabled", "backends", "models", "max_request_body", "forward_usage", "sees_costs", "limits"}

// TokenInput is a token as an admin gives it: the token itself, or its hash (sha256:…, from aigw token).
type TokenInput struct {
	Label, Token, Hash string
}

// BasicInput is a Basic username and password as an admin gives them: the password, or its argon2id hash.
type BasicInput struct {
	Username, Password, PasswordHash string
}

// audit is an entry's detail: what changed, never a credential or its hash. It names the fields, and gives the values
// of one: who raised a limit from 10 to 1000 is what an audit is asked, and amounts are no secret.
type audit struct {
	Fields     []string `json:"fields,omitempty"`
	Credential string   `json:"credential,omitempty"`
	Given      string   `json:"given,omitempty"`
	Token      string   `json:"token,omitempty"`
	// Limits are the client's limits before and after, when they changed.
	Limits *limitsChange `json:"limits,omitempty"`
	Error  string        `json:"error,omitempty"`
}

// limitsChange is a change of a client's limits; null is no limit.
type limitsChange struct {
	Old *config.ClientLimits `json:"old"`
	New *config.ClientLimits `json:"new"`
}

// limitsChanged is what the audit says about a client's limits: nil when they're the same.
func limitsChanged(old, now *config.SpendingLimits) *limitsChange {
	if old.Equal(now) {
		return nil
	}
	of := func(l *config.SpendingLimits) *config.ClientLimits {
		if l == nil {
			return nil
		}
		return &config.ClientLimits{Spending: l}
	}
	return &limitsChange{Old: of(old), New: of(now)}
}

// edit is one admin action: it runs f under d.mu, then records how it went in the audit (in the store's write, or on
// its own when refused), the log and the metric.
func (d *Directory) edit(ctx context.Context, a Actor, action, target string, f func(entry store.AuditEntry, detail *audit) error) error {
	if !d.Enabled() {
		// Counted and logged like any refusal; there's no audit to write it to without store.clients.
		d.done(ctx, a, action, target, KindInvalid)
		return fail(KindInvalid, "clients can't be changed here: store.clients is off")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	detail := &audit{}
	entry := store.AuditEntry{At: d.clk.Now(), User: a.User, Via: a.Via, ClientAddress: a.ClientAddress, Action: action, Target: target, Result: "ok"}
	err := f(entry, detail)
	result := "ok"
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			e = classify(err)
			err = e
		}
		result = e.Kind
		if e.Kind != KindStoreError {
			detail.Error = e.Error()
			entry.Result = result
			b, _ := json.Marshal(detail)
			entry.Detail = string(b)
			if rerr := d.o.Store.Record(ctx, entry); rerr != nil {
				d.log.Warn("recording a refused change in the audit failed", "err", rerr)
			}
		}
	}
	d.done(ctx, a, action, target, result)
	return err
}

// done counts an admin's action by its result and writes its NOTICE line.
func (d *Directory) done(ctx context.Context, a Actor, action, target, result string) {
	d.obs.UIAction(action, result)
	d.log.Log(ctx, logging.LevelNotice, "ui action", "user", a.User, "via", a.Via, "client_address", a.ClientAddress,
		"action", action, "client", target, "result", result)
}

// classify turns a store error into an edit's: a conflict, a missing client, or the store failing.
func classify(err error) *Error {
	switch {
	case errors.Is(err, store.ErrConflict):
		return &Error{Kind: KindConflict, Err: err}
	case errors.Is(err, store.ErrNotFound):
		return &Error{Kind: KindNotFound, Err: err}
	default:
		return &Error{Kind: KindStoreError, Err: fmt.Errorf("the store didn't answer; nothing was changed: %w", err)}
	}
}

// check validates a store client as it would be: against the config, the limits, and every other client's names and
// credentials. A client named as a file client is held back as a move into the store, and may share only that file
// client's credentials. Under d.mu.
func (d *Directory) check(k store.Client) error {
	lim := d.cfg.Store.Clients
	if n := utf8.RuneCountInString(k.Description); n > lim.MaxDescription {
		return fail(KindInvalid, "description: is %d characters; store.clients.max_description is %d", n, lim.MaxDescription)
	}
	if len(k.Tokens) > lim.MaxTokens {
		return fail(KindInvalid, "tokens: a client may have at most %d (store.clients.max_tokens)", lim.MaxTokens)
	}
	for _, t := range k.Tokens {
		if utf8.RuneCountInString(t.Label) > lim.MaxDescription {
			return fail(KindInvalid, "label: is longer than store.clients.max_description (%d)", lim.MaxDescription)
		}
	}
	if err := d.patternBounds(k.ModelsInclude, k.ModelsExclude); err != nil {
		return err
	}
	c := toConfig(k)
	if err := d.cfg.CheckStoreClient(&c); err != nil {
		return &Error{Kind: KindInvalid, Err: err}
	}
	tokens, users := map[string]string{}, map[string]string{}
	move := ""
	for _, f := range d.cfg.Clients {
		if f.Name == k.Name {
			move = f.Name
		}
		for _, h := range f.BearerTokenHashes {
			tokens[h] = f.Name
		}
		if f.Basic != nil {
			users[f.Basic.Username] = f.Name
		}
	}
	for n, o := range d.kept {
		if n == k.Name {
			continue
		}
		for _, t := range o.Tokens {
			tokens[t.Hash] = n
		}
		if o.Basic != nil {
			users[o.Basic.Username] = n
		}
	}
	if sharesCredentials(c, tokens, users, move) {
		return fail(KindInvalid, "credentials: a token or username that another client uses can't be used again")
	}
	return nil
}

// patternBounds bounds a client's model patterns as the web UI keeps them: how many, and how long each is.
func (d *Directory) patternBounds(include, exclude []string) error {
	lim := d.cfg.Store.Clients
	if n := len(include) + len(exclude); n > lim.MaxModelPatterns {
		return fail(KindInvalid, "models: a client may have at most %d patterns (store.clients.max_model_patterns); this has %d", lim.MaxModelPatterns, n)
	}
	for _, p := range append(slices.Clone(include), exclude...) {
		if utf8.RuneCountInString(p) > lim.MaxDescription {
			return fail(KindInvalid, "models: a pattern is longer than store.clients.max_description (%d characters)", lim.MaxDescription)
		}
	}
	return nil
}

// CheckRestriction checks what a draft client may use, its backends and its models, with exactly the checks a save
// runs on them: the web UI's preview refuses what a save would, with the same words.
func (d *Directory) CheckRestriction(backends []string, models *config.ModelFilter) error {
	var include, exclude []string
	if models != nil {
		include, exclude = models.Include, models.Exclude
	}
	if err := d.patternBounds(include, exclude); err != nil {
		return err
	}
	if err := d.cfg.CheckClientRestriction(backends, models); err != nil {
		return &Error{Kind: KindInvalid, Err: err}
	}
	return nil
}

// token makes a token record from what an admin gave: the token, hashed here, or its hash.
func (d *Directory) token(a Actor, in TokenInput, detail *audit) (store.Token, error) {
	var id [8]byte
	_, _ = rand.Read(id[:])
	t := store.Token{ID: hex.EncodeToString(id[:]), Label: in.Label, Created: d.clk.Now(), CreatedBy: a.User}
	detail.Credential, detail.Token = "token", t.ID
	switch {
	case in.Token != "" && in.Hash != "":
		return t, fail(KindInvalid, "token: give the token or its hash, not both")
	case in.Token != "":
		t.Hash, detail.Given = auth.HashToken(in.Token), "value"
	case in.Hash != "":
		t.Hash, detail.Given = in.Hash, "hash"
	default:
		return t, fail(KindInvalid, "token: give a token, or its hash from aigw token")
	}
	return t, nil
}

// basic makes a Basic record from what an admin gave: the password, hashed here, or its hash.
func (d *Directory) basic(ctx context.Context, in BasicInput, detail *audit) (*store.Basic, error) {
	detail.Credential = "basic"
	b := &store.Basic{Username: in.Username}
	switch {
	case in.Password != "" && in.PasswordHash != "":
		return nil, fail(KindInvalid, "basic: give the password or its hash, not both")
	case in.Password != "":
		h, err := d.o.HashPassword(ctx, in.Password)
		if err != nil {
			return nil, fail(KindInvalid, "basic.password: hashing it: %v", err)
		}
		b.PasswordHash, detail.Given = h, "value"
	case in.PasswordHash != "":
		b.PasswordHash, detail.Given = in.PasswordHash, "hash"
	default:
		return nil, fail(KindInvalid, "basic: give a password, or its hash from aigw hash")
	}
	return b, nil
}

func apply(k *store.Client, in Input, all bool) {
	if all || in.has("description") {
		k.Description = in.Description
	}
	if all || in.has("enabled") {
		k.Enabled = in.Enabled
	}
	if all || in.has("backends") {
		k.Backends = in.Backends
	}
	if all || in.has("models") {
		k.ModelsInclude, k.ModelsExclude = nil, nil
		if in.Models != nil {
			k.ModelsInclude, k.ModelsExclude = in.Models.Include, in.Models.Exclude
			if k.ModelsInclude == nil && k.ModelsExclude == nil {
				// A restriction with no lists stays one, so the check refuses it rather than keeping no restriction.
				k.ModelsExclude = []string{}
			}
		}
	}
	if all || in.has("max_request_body") {
		k.MaxRequestBody = in.MaxRequestBody
	}
	if all || in.has("forward_usage") {
		k.ForwardUsage = in.ForwardUsage
	}
	if all || in.has("sees_costs") {
		k.SeesCosts = in.SeesCosts
	}
	if all || in.has("limits") {
		k.Spending = nil
		if in.Limits != nil {
			k.Spending = in.Limits.Spending.Clone()
			if k.Spending == nil {
				// Limits with nothing in them stay so, so the check refuses them rather than keeping no limit.
				k.Spending = &config.SpendingLimits{}
			}
		}
	}
}

// commit writes a client and publishes it: the store first, with its audit entry, then the set in force. Under d.mu.
func (d *Directory) commit(ctx context.Context, k store.Client, create bool, rev int64, entry store.AuditEntry, detail *audit) (Entry, error) {
	b, _ := json.Marshal(detail)
	entry.Detail = string(b)
	var kept store.Client
	var err error
	if create {
		kept, err = d.o.Store.Create(ctx, k, entry)
	} else {
		kept, err = d.o.Store.Update(ctx, k, rev, entry)
	}
	if err != nil {
		return Entry{}, err
	}
	d.kept[kept.Name] = kept
	d.revision++
	d.publish([]string{kept.Name})
	d.prune(ctx)
	return d.entry(kept.Name), nil
}

// entry is the store's client by name: a move into the store shares its name with the file's.
func (d *Directory) entry(name string) Entry {
	for _, e := range d.Entries() {
		if e.Name == name && e.Source == config.SourceStore {
			return e
		}
	}
	return Entry{}
}

// current is a store client by name, or not found. Under d.mu.
func (d *Directory) current(name string) (store.Client, error) {
	k, ok := d.kept[name]
	if !ok {
		if slices.ContainsFunc(d.cfg.Clients, func(c config.Client) bool { return c.Name == name }) {
			return k, fail(KindInvalid, "%s is defined in the config file, which the web UI doesn't change", name)
		}
		return k, fail(KindNotFound, "no client is named %q", name)
	}
	return k, nil
}

// Create makes a client, with a token, a Basic username and password, or both.
func (d *Directory) Create(ctx context.Context, a Actor, name string, in Input, tok *TokenInput, bas *BasicInput) (Entry, error) {
	var out Entry
	err := d.edit(ctx, a, "client_create", name, func(entry store.AuditEntry, detail *audit) error {
		if _, ok := d.kept[name]; ok {
			return fail(KindConflict, "a client named %q exists already", name)
		}
		if len(d.kept) >= d.cfg.Store.Clients.MaxClients {
			return fail(KindInvalid, "the store holds store.clients.max_clients (%d) clients already", d.cfg.Store.Clients.MaxClients)
		}
		now := d.clk.Now()
		k := store.Client{Name: name, Enabled: true, Created: now, CreatedBy: a.User, Updated: now, UpdatedBy: a.User}
		apply(&k, in, false)
		if in.has("enabled") {
			k.Enabled = in.Enabled
		}
		detail.Fields, detail.Limits = in.Set, limitsChanged(nil, k.Spending)
		if tok != nil {
			t, err := d.token(a, *tok, detail)
			if err != nil {
				return err
			}
			k.Tokens = []store.Token{t}
		}
		if bas != nil {
			b, err := d.basic(ctx, *bas, detail)
			if err != nil {
				return err
			}
			k.Basic = b
			if tok != nil {
				detail.Credential = "token, basic"
			}
		}
		if err := d.check(k); err != nil {
			return err
		}
		var err error
		out, err = d.commit(ctx, k, true, 0, entry, detail)
		return err
	})
	return out, err
}

// Update changes a client's fields, if it's still at the revision the admin read.
func (d *Directory) Update(ctx context.Context, a Actor, name string, rev int64, in Input) (Entry, error) {
	var out Entry
	err := d.edit(ctx, a, "client_update", name, func(entry store.AuditEntry, detail *audit) error {
		k, err := d.current(name)
		if err != nil {
			return err
		}
		if k.Revision != rev {
			return fail(KindConflict, "%s changed since it was read: read it again", name)
		}
		before := k.Spending
		apply(&k, in, false)
		k.Updated, k.UpdatedBy = d.clk.Now(), a.User
		detail.Fields, detail.Limits = in.Set, limitsChanged(before, k.Spending)
		if err := d.check(k); err != nil {
			return err
		}
		out, err = d.commit(ctx, k, false, rev, entry, detail)
		return err
	})
	return out, err
}

// Delete deletes a client, if it's still at the revision the admin read.
func (d *Directory) Delete(ctx context.Context, a Actor, name string, rev int64) error {
	return d.edit(ctx, a, "client_delete", name, func(entry store.AuditEntry, _ *audit) error {
		k, err := d.current(name)
		if err != nil {
			return err
		}
		if k.Revision != rev {
			return fail(KindConflict, "%s changed since it was read: read it again", name)
		}
		entry.Detail = "{}"
		if err := d.o.Store.Delete(ctx, name, rev, entry); err != nil {
			return err
		}
		delete(d.kept, name)
		d.revision++
		d.publish([]string{name})
		d.prune(ctx)
		return nil
	})
}

// credentials changes a client's credentials with f, keeping at least one.
func (d *Directory) credentials(ctx context.Context, a Actor, action, name string, f func(k *store.Client, detail *audit) error) (Entry, error) {
	var out Entry
	err := d.edit(ctx, a, action, name, func(entry store.AuditEntry, detail *audit) error {
		k, err := d.current(name)
		if err != nil {
			return err
		}
		rev := k.Revision
		k.Tokens = slices.Clone(k.Tokens)
		if err := f(&k, detail); err != nil {
			return err
		}
		if len(k.Tokens) == 0 && k.Basic == nil {
			return fail(KindInvalid, "a client keeps at least one credential: add another before removing this one")
		}
		k.Updated, k.UpdatedBy = d.clk.Now(), a.User
		if err := d.check(k); err != nil {
			return err
		}
		out, err = d.commit(ctx, k, false, rev, entry, detail)
		return err
	})
	return out, err
}

// AddToken adds a token to a client.
func (d *Directory) AddToken(ctx context.Context, a Actor, name string, in TokenInput) (Entry, error) {
	return d.credentials(ctx, a, "token_add", name, func(k *store.Client, detail *audit) error {
		t, err := d.token(a, in, detail)
		if err != nil {
			return err
		}
		k.Tokens = append(k.Tokens, t)
		return nil
	})
}

// RevokeToken removes a client's token.
func (d *Directory) RevokeToken(ctx context.Context, a Actor, name, id string) (Entry, error) {
	return d.credentials(ctx, a, "token_revoke", name, func(k *store.Client, detail *audit) error {
		i := slices.IndexFunc(k.Tokens, func(t store.Token) bool { return t.ID == id })
		if i < 0 {
			return fail(KindNotFound, "%s has no token %q", name, id)
		}
		k.Tokens = slices.Delete(k.Tokens, i, i+1)
		detail.Credential, detail.Token = "token", id
		return nil
	})
}

// SetBasic sets a client's Basic username and password, replacing any before.
func (d *Directory) SetBasic(ctx context.Context, a Actor, name string, in BasicInput) (Entry, error) {
	return d.credentials(ctx, a, "basic_set", name, func(k *store.Client, detail *audit) error {
		b, err := d.basic(ctx, in, detail)
		if err != nil {
			return err
		}
		k.Basic = b
		return nil
	})
}

// RemoveBasic removes a client's Basic credential.
func (d *Directory) RemoveBasic(ctx context.Context, a Actor, name string) (Entry, error) {
	return d.credentials(ctx, a, "basic_remove", name, func(k *store.Client, detail *audit) error {
		if k.Basic == nil {
			return fail(KindNotFound, "%s has no Basic credential", name)
		}
		k.Basic = nil
		detail.Credential = "basic"
		return nil
	})
}

// Audit reads the audit, newest first.
func (d *Directory) Audit(ctx context.Context, q store.AuditQuery) ([]store.AuditEntry, error) {
	if d.o.Store == nil {
		return nil, nil
	}
	return d.o.Store.Audit(ctx, q)
}

// Record records an action the directory didn't make, in the log and the metric, and in the audit when there's a
// store: a reset of the live view, or a change refused before it reached the directory. A refusal for a role that
// doesn't allow it (forbidden) stays out of the store, so a viewer can't grow the audit without bound: its log line
// and count say it.
func (d *Directory) Record(ctx context.Context, a Actor, action, target, result, why string) {
	d.done(ctx, a, action, target, result)
	if d.o.Store == nil || result == "forbidden" {
		return
	}
	b, _ := json.Marshal(audit{Error: why})
	if err := d.o.Store.Record(ctx, store.AuditEntry{
		At: d.clk.Now(), User: a.User, Via: a.Via, ClientAddress: a.ClientAddress,
		Action: action, Target: target, Result: result, Detail: string(b),
	}); err != nil {
		d.log.Warn("recording a refused change in the audit failed", "err", err)
	}
}
