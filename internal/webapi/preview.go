package webapi

import (
	"encoding/json"
	"net/http"
	"path"

	"github.com/Scrin/aigw/internal/clients"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
)

// previewBody is a draft client's restriction, as the client form has it before it's saved.
type previewBody struct {
	Backends json.RawMessage `json:"backends"`
	Models   json.RawMessage `json:"models"`
}

// previewJSON is what a draft restriction leaves the client, from the backends' lists as they stand.
type previewJSON struct {
	// Visible is what the client's model list would hold: exactly what /v1/models would list for it.
	Visible  []previewEntry   `json:"visible"`
	Backends []previewBackend `json:"backends"`
	Patterns []previewPattern `json:"patterns"`
}

type previewEntry struct {
	ID    string `json:"id"`
	Alias bool   `json:"alias,omitempty"`
}

type previewBackend struct {
	Name string `json:"name"`
	// MayUse is whether the draft's backends allow it; Allowed counts its listed models the draft lets through.
	MayUse   bool `json:"may_use"`
	Ready    bool `json:"ready"`
	Forwards bool `json:"forwards"`
	Listed   int  `json:"listed"`
	Allowed  int  `json:"allowed"`
}

type previewPattern struct {
	List    string `json:"list"`
	Pattern string `json:"pattern"`
	// Matches counts the listed models of the backends the pattern names, whether or not the draft may use them; null
	// while one of them hasn't been discovered yet.
	Matches *int `json:"matches"`
	// Inactive marks a pattern for a backend the draft's backends leave out: it applies once the backend is allowed.
	Inactive bool `json:"inactive,omitempty"`
	// Forwards marks a pattern naming a backend that forwards names it doesn't list: it may match one of those too.
	Forwards bool `json:"forwards,omitempty"`
}

// previewModels answers what a draft restriction would leave a client, so the client form shows it before it's saved:
// a model pattern's backend can be checked, its model only against what the backends list. It reads the config and
// the backends' states, never the store, and changes nothing.
func (a *API) previewModels(w http.ResponseWriter, r *http.Request, _ Viewer) {
	const action = "models_preview"
	invalid := func(err error) {
		a.obs.UIAction(action, clients.KindInvalid)
		writeError(w, http.StatusBadRequest, clients.KindInvalid, err.Error())
	}
	var b previewBody
	if err := decode(r, &b); err != nil {
		invalid(err)
		return
	}
	backends, err := parseBackends(b.Backends)
	if err != nil {
		invalid(err)
		return
	}
	models, err := parseModels(b.Models)
	if err != nil {
		invalid(err)
		return
	}
	if err := a.o.Clients.CheckRestriction(backends, models); err != nil {
		invalid(err)
		return
	}
	access := config.Access{Backends: backends, Models: models}
	rt := a.o.Router
	out := previewJSON{Visible: []previewEntry{}, Backends: []previewBackend{}, Patterns: []previewPattern{}}
	for _, e := range rt.Visible(access) {
		out.Visible = append(out.Visible, previewEntry{ID: e.ID, Alias: e.Alias})
	}
	for _, name := range rt.States.Names() {
		st, _ := rt.States.Get(name)
		pb := previewBackend{Name: name, MayUse: access.AllowsBackend(name), Ready: st.Ready, Forwards: st.ForwardUnknown, Listed: len(st.List)}
		for _, m := range st.List {
			if access.Allows(name, m.ID) {
				pb.Allowed++
			}
		}
		out.Backends = append(out.Backends, pb)
	}
	if models != nil {
		for _, l := range []struct {
			name     string
			patterns []string
		}{{"include", models.Include}, {"exclude", models.Exclude}} {
			for _, p := range l.patterns {
				out.Patterns = append(out.Patterns, a.previewPattern(l.name, p, access))
			}
		}
	}
	a.obs.UIAction(action, "ok")
	a.log.DebugContext(r.Context(), "models preview", "visible", len(out.Visible), "patterns", len(out.Patterns))
	if a.log.Enabled(r.Context(), logging.LevelTrace) {
		a.log.Log(r.Context(), logging.LevelTrace, "models preview draft", "backends", backends, "models", models)
	}
	writeJSON(w, out)
}

// previewPattern counts what one pattern matches among the listed models of the backends it names.
func (a *API) previewPattern(list, p string, access config.Access) previewPattern {
	out := previewPattern{List: list, Pattern: p}
	bp, _, _ := config.SplitModelPattern(p) // the draft passed the checks, so it splits
	out.Inactive = config.LiteralBackend(bp) && !access.AllowsBackend(bp)
	n, ready := 0, true
	for _, name := range a.o.Router.States.Names() {
		if ok, _ := path.Match(bp, name); !ok {
			continue
		}
		st, _ := a.o.Router.States.Get(name)
		out.Forwards = out.Forwards || st.ForwardUnknown
		if !st.Ready {
			ready = false
			continue
		}
		for _, m := range st.List {
			if config.MatchModelPattern(p, name, m.ID) {
				n++
			}
		}
	}
	if ready {
		out.Matches = &n
	}
	return out
}
