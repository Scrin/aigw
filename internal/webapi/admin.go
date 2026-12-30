package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/clients"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/store"
)

// The permissions roles give, in one table: a later role, or a later thing to change, is a row here.
const (
	permClientsRead  = "clients.read"
	permClientsWrite = "clients.write"
	permAuditRead    = "audit.read"
	permLiveReset    = "live.reset"
)

var permissions = map[string]map[string]bool{
	config.RoleViewer: {permClientsRead: true},
	config.RoleAdmin:  {permClientsRead: true, permClientsWrite: true, permAuditRead: true, permLiveReset: true},
}

// can reports whether a role gives a permission. Without auth everyone is a viewer: nobody may change anything.
func can(role, perm string) bool { return permissions[role][perm] }

func (a *API) actor(r *http.Request, v Viewer) clients.Actor {
	return clients.Actor{User: v.User, Via: v.Via, ClientAddress: api.ClientAddress(r.Context())}
}

// action guards an admin action: the role must allow it, and an action that needs the store is refused while it's
// down, before anything is tried. Every refusal is counted and recorded.
func (a *API) action(perm, action string, needsStore bool, h func(http.ResponseWriter, *http.Request, Viewer)) http.Handler {
	return a.authenticated(func(w http.ResponseWriter, r *http.Request, v Viewer) {
		if !can(v.Role, perm) {
			if action != "" {
				a.o.Clients.Record(r.Context(), a.actor(r, v), action, r.PathValue("name"), "forbidden", "the user's role doesn't allow it")
			}
			writeError(w, http.StatusForbidden, "forbidden", "this needs the admin role: give the user role: admin in ui.auth.users")
			return
		}
		if needsStore && a.o.StoreErr != nil && a.o.StoreErr() != nil {
			a.obs.StoreRefused("ui_action")
			w.Header().Set("Retry-After", server.StoreRetryAfter(a.cfg))
			writeError(w, http.StatusServiceUnavailable, "store_unavailable", server.StoreRefusal)
			return
		}
		h(w, r, v)
	})
}

func writeError(w http.ResponseWriter, status int, kind, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "kind": kind})
}

// editError answers a refused or failed edit.
func editError(w http.ResponseWriter, err error) {
	var e *clients.Error
	if !errors.As(err, &e) {
		e = &clients.Error{Kind: clients.KindStoreError, Err: err}
	}
	status := map[string]int{
		clients.KindInvalid: http.StatusBadRequest, clients.KindConflict: http.StatusConflict,
		clients.KindNotFound: http.StatusNotFound, clients.KindStoreError: http.StatusServiceUnavailable,
	}[e.Kind]
	writeError(w, status, e.Kind, e.Error())
}

// clientJSON is a client as the UI's API shows it. Credentials are only ever metadata, and only for admins, with why
// a client is held back.
type clientJSON struct {
	Name           string      `json:"name"`
	Source         string      `json:"source"`
	Enabled        bool        `json:"enabled"`
	Description    string      `json:"description,omitempty"`
	Backends       []string    `json:"backends"`
	Models         *modelsJSON `json:"models,omitempty"`
	MaxRequestBody *int64      `json:"max_request_body,omitempty"`
	ForwardUsage   string      `json:"forward_usage,omitempty"`
	SeesCosts      *bool       `json:"sees_costs,omitempty"`
	// Limits has the config file's shape; left out is no limit.
	Limits         *config.ClientLimits `json:"limits,omitempty"`
	CaptureContent string               `json:"capture_content,omitempty"`
	HeldBack       string               `json:"held_back,omitempty"`
	Why            string               `json:"why,omitempty"`
	Revision       int64                `json:"revision,omitempty"`
	Created        *time.Time           `json:"created,omitempty"`
	CreatedBy      string               `json:"created_by,omitempty"`
	Updated        *time.Time           `json:"updated,omitempty"`
	UpdatedBy      string               `json:"updated_by,omitempty"`
	Tokens         []tokenJSON          `json:"tokens,omitempty"`
	BasicUsername  string               `json:"basic_username,omitempty"`
}

// modelsJSON is a client's model restriction: its include and exclude patterns.
type modelsJSON struct {
	Include []string `json:"include,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
}

func modelsOf(f *config.ModelFilter) *modelsJSON {
	if f == nil {
		return nil
	}
	return &modelsJSON{Include: f.Include, Exclude: f.Exclude}
}

type tokenJSON struct {
	ID        string    `json:"id"`
	Label     string    `json:"label,omitempty"`
	Created   time.Time `json:"created"`
	CreatedBy string    `json:"created_by"`
}

func toJSON(e clients.Entry, admin bool) clientJSON {
	c := e.Client
	out := clientJSON{
		Name: e.Name, Source: e.Source, Enabled: true, Backends: c.Backends, Models: modelsOf(c.Models),
		CaptureContent: c.CaptureContent, HeldBack: e.HeldBack, Limits: c.Limits,
	}
	if c.MaxRequestBody != nil {
		n := int64(*c.MaxRequestBody)
		out.MaxRequestBody = &n
	}
	if c.Streaming != nil {
		out.ForwardUsage = c.Streaming.ForwardUsage
	}
	if c.Costs != nil {
		out.SeesCosts = c.Costs.Responses
	}
	if k := e.Kept; k != nil {
		out.Enabled, out.Description, out.Revision = k.Enabled, k.Description, k.Revision
		created, updated := k.Created, k.Updated
		out.Created, out.CreatedBy, out.Updated, out.UpdatedBy = &created, k.CreatedBy, &updated, k.UpdatedBy
	}
	if !admin {
		return out
	}
	out.Why = e.Why
	if k := e.Kept; k != nil {
		for _, t := range k.Tokens {
			out.Tokens = append(out.Tokens, tokenJSON{ID: t.ID, Label: t.Label, Created: t.Created, CreatedBy: t.CreatedBy})
		}
		if k.Basic != nil {
			out.BasicUsername = k.Basic.Username
		}
	}
	return out
}

func (a *API) listClients(w http.ResponseWriter, _ *http.Request, v Viewer) {
	admin := can(v.Role, permClientsWrite)
	list := []clientJSON{}
	for _, e := range a.o.Clients.Entries() {
		list = append(list, toJSON(e, admin))
	}
	out := map[string]any{"editable": a.o.Clients.Enabled(), "admin": admin, "clients": list}
	if a.cfg.Costs.Enabled {
		// For a limit's form: the currencies to give amounts in, with the backends that bill in each, and whose midnight
		// a day ends at.
		currencies := map[string][]string{}
		for i := range a.cfg.Backends {
			b := &a.cfg.Backends[i]
			c := a.cfg.Settings(b).Currency
			currencies[c] = append(currencies[c], b.Name)
		}
		out["currencies"], out["time_zone"] = currencies, a.cfg.Limits.TimeZone
	}
	writeJSON(w, out)
}

// clientBody is a client as an admin sends it. A key left out leaves the field as it is; null sets it back to its
// default (every backend, every model, the global setting, no limit).
type clientBody struct {
	Name           string          `json:"name"`
	Description    *string         `json:"description"`
	Enabled        *bool           `json:"enabled"`
	Backends       json.RawMessage `json:"backends"`
	Models         json.RawMessage `json:"models"`
	MaxRequestBody json.RawMessage `json:"max_request_body"`
	ForwardUsage   *string         `json:"forward_usage"`
	SeesCosts      json.RawMessage `json:"sees_costs"`
	Limits         json.RawMessage `json:"limits"`
	Revision       int64           `json:"revision"`
	Token          *tokenBody      `json:"token"`
	Basic          *basicBody      `json:"basic"`
}

type tokenBody struct {
	Label string `json:"label"`
	Token string `json:"token"`
	Hash  string `json:"hash"`
}

type basicBody struct {
	Username     string `json:"username"`
	Password     string `json:"password"`
	PasswordHash string `json:"password_hash"`
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("the body isn't what this takes: %w", err)
	}
	return nil
}

// input turns a body into the directory's Input, noting which fields it sets.
func (b clientBody) input() (clients.Input, error) {
	var in clients.Input
	set := func(f string) { in.Set = append(in.Set, f) }
	if b.Description != nil {
		in.Description = *b.Description
		set("description")
	}
	if b.Enabled != nil {
		in.Enabled = *b.Enabled
		set("enabled")
	}
	if b.Backends != nil {
		var err error
		if in.Backends, err = parseBackends(b.Backends); err != nil {
			return in, err
		}
		set("backends")
	}
	if b.Models != nil {
		var err error
		if in.Models, err = parseModels(b.Models); err != nil {
			return in, err
		}
		set("models")
	}
	if b.MaxRequestBody != nil {
		if !bytes.Equal(b.MaxRequestBody, []byte("null")) {
			var n int64
			if err := json.Unmarshal(b.MaxRequestBody, &n); err != nil {
				return in, errors.New("max_request_body: a number of bytes, or null for server.max_request_body")
			}
			in.MaxRequestBody = &n
		}
		set("max_request_body")
	}
	if b.ForwardUsage != nil {
		in.ForwardUsage = *b.ForwardUsage
		set("forward_usage")
	}
	if b.SeesCosts != nil {
		if !bytes.Equal(b.SeesCosts, []byte("null")) {
			var v bool
			if err := json.Unmarshal(b.SeesCosts, &v); err != nil {
				return in, errors.New("sees_costs: true, false, or null for costs.responses")
			}
			in.SeesCosts = &v
		}
		set("sees_costs")
	}
	if b.Limits != nil {
		var err error
		if in.Limits, err = parseLimits(b.Limits); err != nil {
			return in, err
		}
		set("limits")
	}
	return in, nil
}

// parseLimits reads a client's limits as an admin sends them, in the config file's shape, or null for no limit.
func parseLimits(raw json.RawMessage) (*config.ClientLimits, error) {
	if bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var l config.ClientLimits
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return nil, errors.New(`limits: {"spending": {"daily": {"EUR": 1}}} with daily, weekly and monthly amounts by currency, or null for no limit`)
	}
	return &l, nil
}

// parseBackends reads a client's backends as an admin sends them: a list of names, or null for every backend.
func parseBackends(raw json.RawMessage) ([]string, error) {
	if raw == nil || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, errors.New("backends: a list of backends' names, or null for every backend")
	}
	return out, nil
}

// parseModels reads a client's model restriction as an admin sends it: an object with include and exclude lists of
// <backend>/<model> patterns (a list left out or null is none), or null for every model.
func parseModels(raw json.RawMessage) (*config.ModelFilter, error) {
	if raw == nil || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var m config.ModelFilter
	var body struct {
		Include *[]string `json:"include"`
		Exclude *[]string `json:"exclude"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return nil, errors.New(`models: {"include": [...], "exclude": [...]} with <backend>/<model> patterns, or null for every model`)
	}
	if body.Include != nil {
		m.Include = *body.Include
	}
	if body.Exclude != nil {
		m.Exclude = *body.Exclude
	}
	return &m, nil
}

func (a *API) createClient(w http.ResponseWriter, r *http.Request, v Viewer) {
	var b clientBody
	if err := decode(r, &b); err != nil {
		a.o.Clients.Record(r.Context(), a.actor(r, v), "client_create", "", clients.KindInvalid, err.Error())
		writeError(w, http.StatusBadRequest, clients.KindInvalid, err.Error())
		return
	}
	in, err := b.input()
	if err != nil {
		a.o.Clients.Record(r.Context(), a.actor(r, v), "client_create", b.Name, clients.KindInvalid, err.Error())
		writeError(w, http.StatusBadRequest, clients.KindInvalid, err.Error())
		return
	}
	var tok *clients.TokenInput
	if b.Token != nil {
		tok = &clients.TokenInput{Label: b.Token.Label, Token: b.Token.Token, Hash: b.Token.Hash}
	}
	var bas *clients.BasicInput
	if b.Basic != nil {
		bas = &clients.BasicInput{Username: b.Basic.Username, Password: b.Basic.Password, PasswordHash: b.Basic.PasswordHash}
	}
	e, err := a.o.Clients.Create(r.Context(), a.actor(r, v), b.Name, in, tok, bas)
	if err != nil {
		editError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(toJSON(e, true))
}

func (a *API) updateClient(w http.ResponseWriter, r *http.Request, v Viewer) {
	name := r.PathValue("name")
	var b clientBody
	err := decode(r, &b)
	var in clients.Input
	if err == nil {
		in, err = b.input()
	}
	if err == nil && (b.Token != nil || b.Basic != nil || b.Name != "") {
		err = errors.New("credentials and the name aren't changed here: use the client's tokens and basic, or make a new client")
	}
	if err != nil {
		a.o.Clients.Record(r.Context(), a.actor(r, v), "client_update", name, clients.KindInvalid, err.Error())
		writeError(w, http.StatusBadRequest, clients.KindInvalid, err.Error())
		return
	}
	e, err := a.o.Clients.Update(r.Context(), a.actor(r, v), name, b.Revision, in)
	if err != nil {
		editError(w, err)
		return
	}
	writeJSON(w, toJSON(e, true))
}

func (a *API) deleteClient(w http.ResponseWriter, r *http.Request, v Viewer) {
	name := r.PathValue("name")
	rev, err := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
	if err != nil {
		a.o.Clients.Record(r.Context(), a.actor(r, v), "client_delete", name, clients.KindInvalid, "no revision")
		writeError(w, http.StatusBadRequest, clients.KindInvalid, "revision: give the revision the client was read at, as ?revision=")
		return
	}
	if err := a.o.Clients.Delete(r.Context(), a.actor(r, v), name, rev); err != nil {
		editError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) addToken(w http.ResponseWriter, r *http.Request, v Viewer) {
	var b tokenBody
	if err := decode(r, &b); err != nil {
		a.o.Clients.Record(r.Context(), a.actor(r, v), "token_add", r.PathValue("name"), clients.KindInvalid, err.Error())
		writeError(w, http.StatusBadRequest, clients.KindInvalid, err.Error())
		return
	}
	e, err := a.o.Clients.AddToken(r.Context(), a.actor(r, v), r.PathValue("name"), clients.TokenInput{Label: b.Label, Token: b.Token, Hash: b.Hash})
	if err != nil {
		editError(w, err)
		return
	}
	writeJSON(w, toJSON(e, true))
}

func (a *API) revokeToken(w http.ResponseWriter, r *http.Request, v Viewer) {
	e, err := a.o.Clients.RevokeToken(r.Context(), a.actor(r, v), r.PathValue("name"), r.PathValue("id"))
	if err != nil {
		editError(w, err)
		return
	}
	writeJSON(w, toJSON(e, true))
}

func (a *API) setBasic(w http.ResponseWriter, r *http.Request, v Viewer) {
	var b basicBody
	if err := decode(r, &b); err != nil {
		a.o.Clients.Record(r.Context(), a.actor(r, v), "basic_set", r.PathValue("name"), clients.KindInvalid, err.Error())
		writeError(w, http.StatusBadRequest, clients.KindInvalid, err.Error())
		return
	}
	e, err := a.o.Clients.SetBasic(r.Context(), a.actor(r, v), r.PathValue("name"),
		clients.BasicInput{Username: b.Username, Password: b.Password, PasswordHash: b.PasswordHash})
	if err != nil {
		editError(w, err)
		return
	}
	writeJSON(w, toJSON(e, true))
}

func (a *API) removeBasic(w http.ResponseWriter, r *http.Request, v Viewer) {
	e, err := a.o.Clients.RemoveBasic(r.Context(), a.actor(r, v), r.PathValue("name"))
	if err != nil {
		editError(w, err)
		return
	}
	writeJSON(w, toJSON(e, true))
}

// exportClient gives a client made in the web UI as YAML for the config file, audited as it hands out hashes.
func (a *API) exportClient(w http.ResponseWriter, r *http.Request, v Viewer) {
	y, err := a.o.Clients.Export(r.Context(), a.actor(r, v), r.PathValue("name"))
	if err != nil {
		editError(w, err)
		return
	}
	// As JSON, so nothing in it is ever read as a page.
	writeJSON(w, map[string]string{"yaml": y})
}

// generate makes a fresh token or password for the form to fill in: nothing of it is kept, and the answer isn't
// cached anywhere.
func (a *API) generate(w http.ResponseWriter, r *http.Request, _ Viewer) {
	var b struct {
		Kind string `json:"kind"`
	}
	if err := decode(r, &b); err != nil {
		a.obs.UIAction("credential_generate", clients.KindInvalid)
		writeError(w, http.StatusBadRequest, clients.KindInvalid, err.Error())
		return
	}
	value, err := clients.Generate(b.Kind)
	if err != nil {
		a.obs.UIAction("credential_generate", clients.KindInvalid)
		writeError(w, http.StatusBadRequest, clients.KindInvalid, err.Error())
		return
	}
	a.obs.UIAction("credential_generate", "ok")
	writeJSON(w, map[string]string{"kind": b.Kind, "value": value})
}

func (a *API) audit(w http.ResponseWriter, r *http.Request, _ Viewer) {
	q := store.AuditQuery{Limit: 100}
	if s := r.URL.Query().Get("before"); s != "" {
		q.Before, _ = strconv.ParseInt(s, 10, 64)
	}
	if s := r.URL.Query().Get("limit"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 && n <= 1000 {
			q.Limit = n
		}
	}
	entries, err := a.o.Clients.Audit(r.Context(), q)
	if err != nil {
		editError(w, &clients.Error{Kind: clients.KindStoreError, Err: fmt.Errorf("reading the audit: %w", err)})
		return
	}
	if entries == nil {
		entries = []store.AuditEntry{}
	}
	type entryJSON struct {
		ID            int64           `json:"id"`
		At            time.Time       `json:"at"`
		User          string          `json:"user"`
		Via           string          `json:"via"`
		ClientAddress string          `json:"client_address"`
		Action        string          `json:"action"`
		Target        string          `json:"target"`
		Result        string          `json:"result"`
		Detail        json.RawMessage `json:"detail"`
	}
	out := make([]entryJSON, 0, len(entries))
	for _, e := range entries {
		d := json.RawMessage(e.Detail)
		if !json.Valid(d) {
			d = json.RawMessage("{}")
		}
		out = append(out, entryJSON{e.ID, e.At, e.User, e.Via, e.ClientAddress, e.Action, e.Target, e.Result, d})
	}
	writeJSON(w, out)
}

// resetLive forgets the totals, the history and the finished requests, here and in the store.
func (a *API) resetLive(w http.ResponseWriter, r *http.Request, v Viewer) {
	if a.o.Hub == nil {
		writeError(w, http.StatusNotFound, clients.KindNotFound, "there's no live view to reset")
		return
	}
	ctx := r.Context()
	if err := a.o.Hub.Reset(ctx); err != nil {
		a.o.Clients.Record(ctx, a.actor(r, v), "live_reset", "", clients.KindStoreError, "the store couldn't forget the kept view")
		writeError(w, http.StatusServiceUnavailable, clients.KindStoreError, "the store didn't answer; nothing was reset")
		return
	}
	a.o.Clients.Record(context.WithoutCancel(ctx), a.actor(r, v), "live_reset", "", "ok", "")
	w.WriteHeader(http.StatusNoContent)
}
