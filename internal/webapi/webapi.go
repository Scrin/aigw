// Package webapi is the web UI's HTTP API, under the UI's mount: logging in and out, the session, and (with the live
// view) the stream. It authenticates people with their own credentials and sessions, separate from the API's clients,
// and keeps other sites out: no CORS, writes only as same-origin JSON, and without auth only aigw's own host names.
package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/Scrin/aigw/internal/api"
	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/clients"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/live"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/router"
	"github.com/Scrin/aigw/internal/server"
	"github.com/Scrin/aigw/internal/webui"
)

// The session cookie's names: with Secure, the __Secure- prefix, which browsers accept only on a Secure cookie.
const (
	cookieName       = "aigw_ui_session"
	secureCookieName = "__Secure-" + cookieName
)

// Options are what the UI's API needs.
type Options struct {
	Config *config.Config
	// Auth checks UI users' credentials (auth.ForUI).
	Auth     *auth.Authenticator
	Sessions *Sessions
	Observer Observer
	Clock    clock.Clock
	// Files serves the UI's static files (webui.NewHandler).
	Files http.Handler
	// Hub is the live view the stream sends.
	Hub *live.Hub
	// Settings are the effective settings, as check-config prints them, hashes masked.
	Settings []config.Setting
	// Clients is the client directory admins change; nil is the config file's clients alone.
	Clients *clients.Directory
	// Router lists what a draft client's restriction leaves it, for the client form's preview: one over the same
	// backends' states, default backend and aliases as the gateway's, so the preview is what /v1/models would list.
	Router *router.Router
	// StoreErr reports a configured store that's down: actions that need it are refused meanwhile. nil without a store.
	StoreErr func() error
	Log      *slog.Logger
}

// Observer is told about the UI's work, and the actions it refused while the store was down.
type Observer interface {
	observe.UI
	StoreRefused(surface string)
}

// API is the web UI's HTTP API.
type API struct {
	o     Options
	cfg   *config.Config
	obs   Observer
	log   *slog.Logger
	hosts *hostCheck
	// open counts the streams open, against ui.stream.max_streams; closing is closed as aigw shuts down.
	open      atomic.Int64
	closing   chan struct{}
	closeOnce sync.Once
}

// New builds the UI's API.
func New(o Options) *API {
	if o.Observer == nil {
		o.Observer = observe.Nop{}
	}
	if o.Clock == nil {
		o.Clock = clock.Real{}
	}
	if o.Clients == nil {
		o.Clients, _ = clients.New(context.Background(), clients.Options{Config: o.Config, Clock: o.Clock, Log: o.Log})
	}
	return &API{o: o, cfg: o.Config, obs: o.Observer, log: logging.Or(o.Log), hosts: newHostCheck(o.Config), closing: make(chan struct{})}
}

// Routes are the UI's routes, relative to its mount: the files, and the API under /api/.
func (a *API) Routes() []server.UIRoute {
	return []server.UIRoute{
		// Any method, so the API's paths below can be more specific; the files take only GET and HEAD.
		{Path: "/", Handler: a.guard(readOnly(http.StripPrefix(a.cfg.UIMount(), a.o.Files))), Files: true},
		{Method: http.MethodPost, Path: "/api/login", Handler: a.guard(a.write(http.HandlerFunc(a.login)))},
		{Method: http.MethodPost, Path: "/api/logout", Handler: a.guard(a.write(a.authenticated(a.logout)))},
		{Method: http.MethodGet, Path: "/api/session", Handler: a.guard(a.authenticated(a.session))},
		{Method: http.MethodGet, Path: "/api/stream", Handler: a.guard(a.authenticated(a.stream))},
		{Method: http.MethodGet, Path: "/api/settings", Handler: a.guard(a.authenticated(a.settings))},
		{Method: http.MethodGet, Path: "/api/clients", Handler: a.guard(a.action(permClientsRead, "", false, a.listClients))},
		{Method: http.MethodPost, Path: "/api/clients", Handler: a.guard(a.write(a.action(permClientsWrite, "client_create", true, a.createClient)))},
		{Method: http.MethodPatch, Path: "/api/clients/{name}", Handler: a.guard(a.write(a.action(permClientsWrite, "client_update", true, a.updateClient)))},
		{Method: http.MethodDelete, Path: "/api/clients/{name}", Handler: a.guard(a.write(a.action(permClientsWrite, "client_delete", true, a.deleteClient)))},
		{Method: http.MethodPost, Path: "/api/clients/{name}/tokens", Handler: a.guard(a.write(a.action(permClientsWrite, "token_add", true, a.addToken)))},
		{Method: http.MethodDelete, Path: "/api/clients/{name}/tokens/{id}", Handler: a.guard(a.write(a.action(permClientsWrite, "token_revoke", true, a.revokeToken)))},
		{Method: http.MethodPut, Path: "/api/clients/{name}/basic", Handler: a.guard(a.write(a.action(permClientsWrite, "basic_set", true, a.setBasic)))},
		{Method: http.MethodDelete, Path: "/api/clients/{name}/basic", Handler: a.guard(a.write(a.action(permClientsWrite, "basic_remove", true, a.removeBasic)))},
		{Method: http.MethodGet, Path: "/api/clients/{name}/export", Handler: a.guard(a.action(permClientsWrite, "client_export", true, a.exportClient))},
		{Method: http.MethodPost, Path: "/api/clients/preview-models", Handler: a.guard(a.write(a.action(permClientsWrite, "models_preview", false, a.previewModels)))},
		{Method: http.MethodPost, Path: "/api/credentials/generate", Handler: a.guard(a.write(a.action(permClientsWrite, "credential_generate", false, a.generate)))},
		{Method: http.MethodGet, Path: "/api/audit", Handler: a.guard(a.action(permAuditRead, "", true, a.audit))},
		{Method: http.MethodPost, Path: "/api/live/reset", Handler: a.guard(a.write(a.action(permLiveReset, "live_reset", true, a.resetLive)))},
		{Path: "/api/", Handler: a.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, fmt.Sprintf("the web UI's API has no %s %s", server.Method(r.Method), r.URL.Path), http.StatusNotFound)
		}))},
	}
}

// readOnly answers anything but GET and HEAD with 405.
func readOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "the web UI's files can only be read", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Viewer is who a request is from.
type Viewer struct {
	// User is the UI user's name, or "" without auth.
	User string `json:"user"`
	Role string `json:"role"`
	// Via is how they were recognised: session, header or none (ui.auth: none).
	Via     string `json:"via"`
	session *session
}

// guard sets the headers every UI response carries and, without auth, answers only aigw's own host names.
func (a *API) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webui.SecurityHeaders(w.Header())
		if a.hosts != nil && !a.hosts.allowed(r.Host) {
			a.obs.UIRefused("unknown_host")
			http.Error(w, fmt.Sprintf("aigw's web UI doesn't answer to the host %q: without ui.auth users, it answers only its own names, "+
				"so a web page can't reach it through someone's browser. Add the name to ui.allowed_hosts, or set ui.auth users", shortHost(r.Host)),
				http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// write lets through only same-origin JSON: a page on another site can't send a JSON body without a preflight that
// the UI's routes never answer, and a browser says where a request comes from in Sec-Fetch-Site or Origin. A request
// with neither comes from a program, not a page, and can't carry a browser's cookie on another site's behalf.
func (a *API) write(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			a.obs.UIRefused("cross_site")
			http.Error(w, "the web UI takes changes only from its own pages", http.StatusForbidden)
			return
		}
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			a.obs.UIRefused("not_json")
			http.Error(w, "send the body as application/json", http.StatusUnsupportedMediaType)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, int64(a.cfg.Server.MaxRequestBody))
		next.ServeHTTP(w, r)
	})
}

func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		return err == nil && strings.EqualFold(u.Host, r.Host)
	}
	return true
}

// authenticated finds who a request is from: its session cookie, else an Authorization header (a UI user's token or
// password, for scripts), else nobody, answered 401. Without auth everyone is let in.
func (a *API) authenticated(next func(http.ResponseWriter, *http.Request, Viewer)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, status := a.viewer(r)
		switch status {
		case http.StatusOK:
			if v.User != "" {
				trace.SpanFromContext(r.Context()).SetAttributes(attribute.String("aigw.ui.user", v.User))
			}
			next(w, r, v)
			return
		case http.StatusServiceUnavailable:
			w.Header().Set("Retry-After", auth.RetryAfter)
			http.Error(w, "too many password checks are waiting; try again shortly, or use a token", http.StatusServiceUnavailable)
		default:
			a.obs.UIRefused("unauthenticated")
			// A Bearer challenge: a Basic one would make a browser prompt, then attach the password it cached to every
			// request on its own, which is what lets another site's page act with it.
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+a.cfg.Auth.Realm+` web UI"`)
			http.Error(w, "log in first: no session, or it has ended", http.StatusUnauthorized)
		}
	})
}

func (a *API) viewer(r *http.Request) (Viewer, int) {
	if a.cfg.UI.Auth.None {
		return Viewer{Role: config.RoleViewer, Via: "none"}, http.StatusOK
	}
	for _, name := range []string{secureCookieName, cookieName} {
		if c, err := r.Cookie(name); err == nil {
			if ss, ok := a.o.Sessions.Lookup(c.Value); ok {
				return Viewer{User: ss.user, Role: ss.role, Via: "session", session: ss}, http.StatusOK
			}
		}
	}
	if h := r.Header.Get("Authorization"); h != "" {
		o := a.o.Auth.Check(r.Context(), auth.FromAuthorization(h))
		switch {
		case o.Result == auth.ResultBusy:
			return Viewer{}, http.StatusServiceUnavailable
		case o.OK():
			return Viewer{User: o.Client, Role: a.role(o.Client), Via: "header"}, http.StatusOK
		}
	}
	return Viewer{}, http.StatusUnauthorized
}

func (a *API) role(user string) string {
	for _, u := range a.cfg.UI.Auth.Users {
		if u.Name == user {
			return u.EffectiveRole()
		}
	}
	return config.RoleViewer
}

type loginBody struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if a.cfg.UI.Auth.None {
		writeJSON(w, Viewer{Role: config.RoleViewer, Via: "none"})
		return
	}
	var b loginBody
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil || b.Username == "" {
		http.Error(w, `send {"username": …, "password": …}`, http.StatusBadRequest)
		return
	}
	o := a.o.Auth.Check(ctx, auth.Credential{Scheme: auth.SchemeBasic, Username: b.Username, Password: b.Password})
	if o.Result == auth.ResultBusy {
		w.Header().Set("Retry-After", auth.RetryAfter)
		http.Error(w, "too many password checks are waiting; try again shortly", http.StatusServiceUnavailable)
		return
	}
	if !o.OK() {
		// The username isn't logged: people type passwords into it.
		a.log.InfoContext(ctx, "ui login refused", "result", o.Result, "client_address", api.ClientAddress(ctx))
		// One answer for every failure, so it doesn't say which users exist.
		http.Error(w, "wrong username or password", http.StatusUnauthorized)
		return
	}
	role := a.role(o.Client)
	id, _ := a.o.Sessions.Create(o.Client, role, a.fingerprint(o.Client))
	http.SetCookie(w, a.cookie(r, id, 0))
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("aigw.ui.user", o.Client))
	a.log.Log(ctx, logging.LevelNotice, "ui login", "user", o.Client, "client_address", api.ClientAddress(ctx))
	writeJSON(w, Viewer{User: o.Client, Role: role, Via: "session"})
}

func (a *API) logout(w http.ResponseWriter, r *http.Request, v Viewer) {
	if v.session != nil {
		a.o.Sessions.End(v.session, "logout")
		a.log.Log(r.Context(), logging.LevelNotice, "ui logout", "user", v.User, "client_address", api.ClientAddress(r.Context()))
	}
	// Both names, whichever the browser holds.
	for _, name := range []string{cookieName, secureCookieName} {
		// An expired cookie, to clear the browser's: Secure as it was set.
		c := a.cookie(r, "", -1) //nolint:gosec // see above
		c.Name, c.Secure = name, name == secureCookieName || c.Secure
		http.SetCookie(w, c)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) session(w http.ResponseWriter, _ *http.Request, v Viewer) {
	writeJSON(w, v)
}

// settings are the effective settings, which every UI user may see: in v1 every user is trusted with aigw's state.
func (a *API) settings(w http.ResponseWriter, _ *http.Request, _ Viewer) {
	s := a.o.Settings
	if s == nil {
		s = []config.Setting{}
	}
	writeJSON(w, s)
}

// cookie is the session cookie: HttpOnly, SameSite=Strict, on the UI's path; Secure, with the __Secure- name, when
// secure_cookie is always, or auto and the client reached aigw over HTTPS. It has no expiry: it ends with the
// browser, and the server ends the session on its own terms.
func (a *API) cookie(r *http.Request, value string, maxAge int) *http.Cookie {
	mode := a.cfg.UI.Auth.Session.SecureCookie
	secure := mode == config.SecureCookieAlways || (mode == config.SecureCookieAuto && server.Scheme(r.Context()) == "https")
	name := cookieName
	if secure {
		name = secureCookieName
	}
	// Secure follows ui.auth.session.secure_cookie: the UI must work over plain HTTP on a trusted network too.
	return &http.Cookie{ //nolint:gosec // see above
		Name: name, Value: value, Path: a.cfg.UIMount() + "/", MaxAge: maxAge,
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode,
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// hostCheck tells aigw's own names from others, for a UI without auth: IP addresses, localhost, names without a dot,
// the listeners' hosts and ui.allowed_hosts. It's nil when every name is answered: with users, or allowed_hosts "*".
type hostCheck struct {
	names map[string]bool
}

func newHostCheck(cfg *config.Config) *hostCheck {
	if !cfg.UI.Auth.None || slices.Contains(cfg.UI.AllowedHosts, "*") {
		return nil
	}
	h := &hostCheck{names: map[string]bool{}}
	for _, n := range cfg.UI.AllowedHosts {
		h.names[normaliseHost(n)] = true
	}
	for _, l := range []string{cfg.Server.Listen, cfg.UI.Listen} {
		if host, _, err := net.SplitHostPort(l); err == nil && host != "" {
			h.names[normaliseHost(host)] = true
		}
	}
	return h
}

func normaliseHost(h string) string { return strings.TrimSuffix(strings.ToLower(h), ".") }

func (h *hostCheck) allowed(hostport string) bool {
	host := hostport
	if hh, _, err := net.SplitHostPort(hostport); err == nil {
		host = hh
	}
	host = normaliseHost(strings.Trim(host, "[]"))
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || (host != "" && !strings.Contains(host, ".")) || h.names[host]
}

// shortHost bounds a Host header for an error message.
func shortHost(h string) string {
	if len(h) > 100 {
		return h[:100] + "…"
	}
	return h
}

// ErrNoUI is what serve says when the UI is on but this build has none.
var ErrNoUI = errors.New("ui.enabled: this build has no web UI; build with -tags embed (after `npm run build` in web/), or use the image")

// Run keeps the sessions, ending them as they expire, until ctx is done.
func (a *API) Run(ctx context.Context) { a.o.Sessions.Run(ctx) }
