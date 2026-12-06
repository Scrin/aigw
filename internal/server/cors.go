package server

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

// cors answers browsers on other origins: preflights on the API's routes, and the headers that let a page read a
// response. Credentials aren't involved: clients send their token in Authorization themselves, so the browser needn't
// attach cookies or cached credentials, and Access-Control-Allow-Credentials is never sent.
type cors struct {
	any     bool
	origins []string
	headers string // the allowed request headers, "" to allow those a preflight asks for
	maxAge  string
	expose  string
	obs     observe.HTTP
}

// corsMethods are the methods the API's routes take.
const corsMethods = "GET, POST, DELETE, OPTIONS"

func newCORS(cfg *config.Config, obs observe.HTTP) *cors {
	c := cfg.Server.CORS
	if len(c.AllowedOrigins) == 0 {
		return nil
	}
	p := &cors{obs: obs, maxAge: strconv.Itoa(int(c.MaxAge.D().Seconds())), headers: strings.Join(c.AllowedHeaders, ", ")}
	for _, o := range c.AllowedOrigins {
		if o == "*" {
			p.any = true
			continue
		}
		p.origins = append(p.origins, strings.ToLower(strings.TrimSuffix(o, "/")))
	}
	// A page may read the trace headers and every response header aigw forwards from a backend.
	expose := []string{"X-Trace-Id", "Traceresponse", "X-Request-Id"}
	add := func(hs []string) {
		for _, h := range hs {
			if h = http.CanonicalHeaderKey(h); !slices.Contains(expose, h) {
				expose = append(expose, h)
			}
		}
	}
	add(cfg.Headers.ForwardToClient)
	for _, b := range cfg.Backends {
		add(b.Headers.ForwardToClient)
	}
	p.expose = strings.Join(expose, ", ")
	return p
}

func (p *cors) allowed(origin string) bool {
	return p.any || slices.Contains(p.origins, strings.ToLower(origin))
}

// allowOrigin sets the origin a response is for: "*" when any origin is allowed, else the request's own, which then
// varies the response by Origin for caches.
func (p *cors) allowOrigin(h http.Header, origin string) {
	if p.any {
		h.Set("Access-Control-Allow-Origin", "*")
		return
	}
	h.Set("Access-Control-Allow-Origin", origin)
	h.Add("Vary", "Origin")
}

// isPreflight reports whether a request is a CORS preflight.
func isPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions && r.Header.Get("Origin") != "" && r.Header.Get("Access-Control-Request-Method") != ""
}

// request adds the CORS headers to a cross-origin request's response, when its origin is allowed.
func (p *cors) request(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if p == nil || origin == "" || isPreflight(r) {
		return
	}
	if !p.allowed(origin) {
		p.obs.CORS("request", "denied")
		return
	}
	p.allowOrigin(w.Header(), origin)
	w.Header().Set("Access-Control-Expose-Headers", p.expose)
	p.obs.CORS("request", "allowed")
}

// preflight answers OPTIONS on an API route: 204 with the CORS headers for an allowed origin, 403 for another, and a
// plain 204 naming the methods for an OPTIONS that isn't a preflight. No credential is needed: browsers never send one
// with a preflight.
func (p *cors) preflight(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	if !isPreflight(r) || p == nil {
		h.Set("Allow", corsMethods)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	origin := r.Header.Get("Origin")
	if !p.allowed(origin) {
		p.obs.CORS("preflight", "denied")
		http.Error(w, "forbidden: this origin may not call aigw (server.cors.allowed_origins)", http.StatusForbidden)
		return
	}
	p.allowOrigin(h, origin)
	h.Set("Access-Control-Allow-Methods", corsMethods)
	if p.headers != "" {
		h.Set("Access-Control-Allow-Headers", p.headers)
	} else if asked := r.Header.Get("Access-Control-Request-Headers"); asked != "" {
		h.Set("Access-Control-Allow-Headers", asked)
		h.Add("Vary", "Access-Control-Request-Headers")
	}
	h.Set("Access-Control-Max-Age", p.maxAge)
	w.WriteHeader(http.StatusNoContent)
	p.obs.CORS("preflight", "allowed")
}
