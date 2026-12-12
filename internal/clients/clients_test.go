package clients

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/observe"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/memory"
	"github.com/Scrin/aigw/internal/store/storetest"
)

const fileConfig = `
clients:
  - { name: laptop, bearer_token_hashes: ["%LAPTOP"] }
metrics: { auth: none }
backends:
  - { name: ollama, apis: { openai: { base_url: "http://ollama.example.com/v1" } } }
  - { name: vllm, apis: { openai: { base_url: "http://vllm.example.com/v1" } } }
store: { driver: sqlite, sqlite: { path: /tmp/unused.db }, clients: { enabled: true, max_clients: 3, max_tokens: 2 } }
`

type recorder struct {
	observe.Nop
	mu      sync.Mutex
	actions map[string]int
	inForce map[string]int
	held    map[string]int
}

func (r *recorder) UIAction(action, result string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.actions[action+"/"+result]++
}

func (r *recorder) ClientsInForce(src string, n int) { r.mu.Lock(); r.inForce[src] = n; r.mu.Unlock() }

func (r *recorder) ClientsHeldBack(why string, n int) { r.mu.Lock(); r.held[why] = n; r.mu.Unlock() }

type fixture struct {
	t       *testing.T
	cfg     *config.Config
	mem     *memory.Store
	faulty  *storetest.Faulty
	st      store.Store
	dir     *Directory
	obs     *recorder
	changes [][]string
}

func parse(t *testing.T, yaml string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte(strings.ReplaceAll(yaml, "%LAPTOP", auth.HashToken("aigw_laptop"))))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newFixture(t *testing.T, cfg *config.Config, mem *memory.Store) *fixture {
	t.Helper()
	f := &fixture{t: t, cfg: cfg, mem: mem, obs: &recorder{actions: map[string]int{}, inForce: map[string]int{}, held: map[string]int{}}}
	f.faulty = &storetest.Faulty{Driver: memory.Driver{Store: mem}}
	st, _, err := f.faulty.Open(context.Background(), store.Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.st = st
	f.dir, err = New(context.Background(), Options{
		Config: cfg, Store: st.Clients(), Editable: true, Clock: clock.NewManual(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)), Observer: f.obs,
		HashPassword: func(_ context.Context, pw string) (string, error) { return auth.HashPassword(pw) },
		OnChange:     func(_ *config.ClientSet, _ []Entry, changed []string) { f.changes = append(f.changes, changed) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

var admin = Actor{User: "alice", Via: "session", ClientAddress: "192.0.2.1"}

func kind(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

func TestCreateEditDelete(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	e, err := f.dir.Create(ctx, admin, "agent", Input{Set: []string{"description", "backends"}, Description: "the CI agent", Backends: []string{"ollama"}},
		&TokenInput{Label: "ci", Token: "aigw_agent"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.HeldBack != "" || e.Kept.Revision != 1 || !e.Kept.Enabled || e.Kept.Tokens[0].Hash != auth.HashToken("aigw_agent") {
		t.Errorf("created %+v", e)
	}
	set := f.dir.Set()
	if cs, ok := set.Settings("agent"); !ok || len(cs.Backends) != 1 || set.Source["agent"] != config.SourceStore {
		t.Errorf("not in force: %+v", cs)
	}
	if f.obs.inForce["store"] != 1 || f.obs.inForce["file"] != 1 {
		t.Errorf("in force %v", f.obs.inForce)
	}
	// An update at a stale revision conflicts; at the right one it applies.
	if _, err := f.dir.Update(ctx, admin, "agent", 7, Input{Set: []string{"enabled"}}); kind(err) != KindConflict {
		t.Errorf("a stale update: %v", err)
	}
	e, err = f.dir.Update(ctx, admin, "agent", 1, Input{Set: []string{"enabled"}, Enabled: false})
	if err != nil || e.Kept.Enabled || !f.dir.Set().Disabled["agent"] {
		t.Fatalf("disable: %+v %v", e, err)
	}
	// Credentials: a Basic password, hashed here; a token's revocation; never the last credential.
	if e, err = f.dir.SetBasic(ctx, admin, "agent", BasicInput{Username: "agent", Password: "pw"}); err != nil || e.Kept.Basic == nil ||
		!strings.HasPrefix(e.Kept.Basic.PasswordHash, "$argon2id$") {
		t.Fatalf("basic: %+v %v", e.Kept, err)
	}
	if e, err = f.dir.RevokeToken(ctx, admin, "agent", e.Kept.Tokens[0].ID); err != nil || len(e.Kept.Tokens) != 0 {
		t.Fatalf("revoke: %+v %v", e.Kept, err)
	}
	if _, err := f.dir.RemoveBasic(ctx, admin, "agent"); kind(err) != KindInvalid {
		t.Errorf("removing the last credential: %v", err)
	}
	e, _ = f.dir.AddToken(ctx, admin, "agent", TokenInput{Hash: auth.HashToken("aigw_agent2")})
	if err := f.dir.Delete(ctx, admin, "agent", e.Kept.Revision); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.dir.Set().Settings("agent"); ok {
		t.Error("a deleted client is still in force")
	}
	// The audit: every change, newest first, with what changed and never a credential.
	entries, _ := f.dir.Audit(ctx, store.AuditQuery{Limit: 20})
	var actions []string
	for _, a := range entries {
		actions = append(actions, a.Action+"/"+a.Result)
		if strings.Contains(a.Detail, "aigw_agent") || strings.Contains(a.Detail, "sha256:") || strings.Contains(a.Detail, "$argon2id") {
			t.Errorf("the audit holds a credential: %s", a.Detail)
		}
		if a.User != "alice" || a.ClientAddress != "192.0.2.1" {
			t.Errorf("an entry's actor: %+v", a)
		}
	}
	want := "client_delete/ok token_add/ok basic_remove/invalid token_revoke/ok basic_set/ok client_update/ok client_update/conflict client_create/ok"
	if strings.Join(actions, " ") != want {
		t.Errorf("audit %v\nwant %s", actions, want)
	}
	if f.obs.actions["client_create/ok"] != 1 || f.obs.actions["client_update/conflict"] != 1 {
		t.Errorf("actions %v", f.obs.actions)
	}
}

func TestRefusals(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	tok := func(s string) *TokenInput { return &TokenInput{Token: s} }
	if _, err := f.dir.Create(ctx, admin, "a", Input{}, tok("aigw_a"), nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		in    Input
		token *TokenInput
		basic *BasicInput
		kind  string
		want  string
	}{
		{"a", Input{}, tok("aigw_x"), nil, KindConflict, "exists already"},
		{"b", Input{}, nil, nil, KindInvalid, "credentials: a client needs"},
		{"b", Input{}, tok("aigw_a"), nil, KindInvalid, "another client uses"},
		{"b", Input{}, tok("aigw_laptop"), nil, KindInvalid, "another client uses"},
		{"b", Input{}, &TokenInput{Token: "x", Hash: "y"}, nil, KindInvalid, "not both"},
		{"b", Input{}, &TokenInput{Hash: "sha256:nope"}, nil, KindInvalid, "isn't sha256"},
		{"b", Input{Set: []string{"backends"}, Backends: []string{}}, tok("aigw_b"), nil, KindInvalid, "an empty list would allow nothing"},
		{"b", Input{Set: []string{"backends"}, Backends: []string{"gone"}}, tok("aigw_b"), nil, KindInvalid, `no backend is named "gone"`},
		{"b", Input{Set: []string{"description"}, Description: strings.Repeat("x", 501)}, tok("aigw_b"), nil, KindInvalid, "max_description"},
		{"bad name", Input{}, tok("aigw_b"), nil, KindInvalid, "must be letters"},
		{"b", Input{}, nil, &BasicInput{Username: "u"}, KindInvalid, "give a password"},
	} {
		_, err := f.dir.Create(ctx, admin, tc.name, tc.in, tc.token, tc.basic)
		if kind(err) != tc.kind || err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %+v: %v, want %s %q", tc.name, tc.in, err, tc.kind, tc.want)
		}
	}
	if _, err := f.dir.Update(ctx, admin, "laptop", 1, Input{}); kind(err) != KindInvalid || !strings.Contains(err.Error(), "config file") {
		t.Errorf("editing a file client: %v", err)
	}
	if _, err := f.dir.Update(ctx, admin, "ghost", 1, Input{}); kind(err) != KindNotFound {
		t.Errorf("editing nothing: %v", err)
	}
	// The cap: three store clients at most.
	_, _ = f.dir.Create(ctx, admin, "b", Input{}, tok("aigw_b"), nil)
	_, _ = f.dir.Create(ctx, admin, "c", Input{}, tok("aigw_c"), nil)
	if _, err := f.dir.Create(ctx, admin, "d", Input{}, tok("aigw_d"), nil); kind(err) != KindInvalid || !strings.Contains(err.Error(), "max_clients") {
		t.Errorf("past max_clients: %v", err)
	}
	if f.obs.actions["client_create/invalid"] < 10 {
		t.Errorf("refusals counted %v", f.obs.actions)
	}
}

func TestStoreFailureChangesNothing(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	f.faulty.FailClientWrites(errors.New("disk full"))
	before := f.dir.Set()
	_, err := f.dir.Create(ctx, admin, "a", Input{}, &TokenInput{Token: "aigw_a"}, nil)
	if kind(err) != KindStoreError || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("a failed write: %v", err)
	}
	if f.dir.Set() != before || len(f.dir.Entries()) != 1 {
		t.Error("a failed write changed the set in force")
	}
	if f.obs.actions["client_create/store_error"] != 1 {
		t.Errorf("actions %v", f.obs.actions)
	}
}

// TestHeldBack: at load, a store client the file now defines is held back as file_defines, and one whose backend
// the file lost as invalid; their credentials aren't in force, and an edit can bring the invalid one back.
func TestHeldBack(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	cfg := parse(t, fileConfig)
	f := newFixture(t, cfg, mem)
	if _, err := f.dir.Create(ctx, admin, "dev", Input{Set: []string{"backends"}, Backends: []string{"vllm"}}, &TokenInput{Token: "aigw_dev"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dir.Create(ctx, admin, "ci", Input{}, &TokenInput{Token: "aigw_ci"}, nil); err != nil {
		t.Fatal(err)
	}
	_ = f.st.Close()
	// The next aigw: the file has no vllm, and defines ci itself.
	cfg2 := parse(t, strings.Replace(strings.Replace(fileConfig, `  - { name: vllm, apis: { openai: { base_url: "http://vllm.example.com/v1" } } }
`, "", 1), `  - { name: laptop`, `  - { name: ci, bearer_token_hashes: ["`+auth.HashToken("aigw_ci_file")+`"] }
  - { name: laptop`, 1))
	g := newFixture(t, cfg2, mem)
	byName := map[string]Entry{}
	for _, e := range g.dir.Entries() {
		byName[e.Name+"/"+e.Source] = e
	}
	if e := byName["ci/store"]; e.HeldBack != HeldFileDefines {
		t.Errorf("ci: %+v", e)
	}
	if e := byName["dev/store"]; e.HeldBack != HeldInvalid || !strings.Contains(e.Why, "vllm") {
		t.Errorf("dev: %+v", e)
	}
	if _, ok := g.dir.Set().Settings("dev"); ok {
		t.Error("a held-back client is in force")
	}
	if g.obs.held["file_defines"] != 1 || g.obs.held["invalid"] != 1 {
		t.Errorf("held back %v", g.obs.held)
	}
	e := byName["dev/store"]
	if _, err := g.dir.Update(ctx, admin, "dev", e.Kept.Revision, Input{Set: []string{"backends"}}); err != nil {
		t.Fatalf("fixing a held-back client: %v", err)
	}
	if _, ok := g.dir.Set().Settings("dev"); !ok {
		t.Error("a fixed client isn't in force")
	}
}

// TestMoveFromTheFile: a store client may be created with a file client's name and that client's credentials; it's
// held back until the file's goes, while another client's credentials are still refused.
func TestMoveFromTheFile(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	f := newFixture(t, parse(t, fileConfig), mem)
	if _, err := f.dir.Create(ctx, admin, "x", Input{}, &TokenInput{Token: "aigw_x"}, nil); err != nil {
		t.Fatal(err)
	}
	e, err := f.dir.Create(ctx, admin, "laptop", Input{}, &TokenInput{Hash: auth.HashToken("aigw_laptop")}, nil)
	if err != nil || e.HeldBack != HeldFileDefines {
		t.Fatalf("a move into the store: %+v %v", e, err)
	}
	if _, err := f.dir.AddToken(ctx, admin, "laptop", TokenInput{Token: "aigw_x"}); kind(err) != KindInvalid {
		t.Errorf("another client's token on a moving client: %v", err)
	}
	_ = f.st.Close()
	g := newFixture(t, parse(t, strings.Replace(fileConfig, `  - { name: laptop, bearer_token_hashes: ["%LAPTOP"] }`, "  []", 1)), mem)
	if set := g.dir.Set(); set.Source["laptop"] != config.SourceStore {
		t.Errorf("the moved client isn't in force from the store: %v", set.Source)
	}
}

func TestReloadAfterTheStoreChanged(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	f := newFixture(t, parse(t, fileConfig), mem)
	if err := f.dir.Reload(ctx); err != nil || len(f.changes) != 1 {
		t.Errorf("a reload without changes published: %v %d", err, len(f.changes))
	}
	_, _ = f.st.Clients().Create(ctx, store.Client{Name: "elsewhere", Enabled: true, Tokens: []store.Token{{ID: "t", Hash: auth.HashToken("aigw_e")}}}, store.AuditEntry{})
	if err := f.dir.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.dir.Set().Settings("elsewhere"); !ok {
		t.Error("a client written elsewhere wasn't loaded")
	}
}

func TestExport(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, parse(t, fileConfig), memory.New())
	_, _ = f.dir.Create(ctx, admin, "agent", Input{Set: []string{"backends", "forward_usage"}, Backends: []string{"ollama"}, ForwardUsage: "always"},
		&TokenInput{Token: "aigw_agent"}, &BasicInput{Username: "agent", PasswordHash: "$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g"})
	y, err := f.dir.Export(ctx, admin, "agent")
	if err != nil {
		t.Fatal(err)
	}
	cfg := parse(t, "clients:\n"+indent(y)+fileConfigWithoutClients)
	if c := cfg.Clients[0]; c.Name != "agent" || c.BearerTokenHashes[0] != auth.HashToken("aigw_agent") || c.Basic == nil || c.Streaming.ForwardUsage != "always" {
		t.Errorf("the export didn't parse back: %+v\n%s", c, y)
	}
	got, _ := f.dir.Audit(ctx, store.AuditQuery{Limit: 20})
	if len(got) == 0 || got[0].Action != "client_export" || got[0].Target != "agent" || got[0].Result != "ok" {
		t.Errorf("the export isn't in the audit: %+v", got)
	}

	// A file client's hashes are never handed out: its entry is in the file already.
	y, err = f.dir.Export(ctx, admin, "laptop")
	if kind(err) != KindInvalid || y != "" {
		t.Errorf("a file client exported: %v\n%s", err, y)
	}
	// A move into the store, held back while the file defines it, exports its own credentials, not the file's.
	if _, err := f.dir.Create(ctx, admin, "laptop", Input{}, &TokenInput{Token: "aigw_mine"}, nil); err != nil {
		t.Fatal(err)
	}
	y, err = f.dir.Export(ctx, admin, "laptop")
	if err != nil || !strings.Contains(y, auth.HashToken("aigw_mine")) || strings.Contains(y, auth.HashToken("aigw_laptop")) {
		t.Errorf("a held-back move exported the wrong client: %v\n%s", err, y)
	}
	if _, err := f.dir.Export(ctx, admin, "nobody"); kind(err) != KindNotFound {
		t.Errorf("an unknown client: %v", err)
	}
	// An export that can't be audited isn't answered.
	f.faulty.FailClientWrites(errors.New("disk full"))
	if y, err := f.dir.Export(ctx, admin, "agent"); kind(err) != KindStoreError || y != "" {
		t.Errorf("an export the audit didn't record: %v\n%s", err, y)
	}
	f.faulty.FailClientWrites(nil)
	if f.obs.actions["client_export/ok"] != 2 || f.obs.actions["client_export/invalid"] != 1 || f.obs.actions["client_export/store_error"] != 1 {
		t.Errorf("exports counted: %v", f.obs.actions)
	}
}

// TestHashAuthCantRead: a password hash that looks right but that auth can't read (a parameter of 0, part of it lost
// when pasted) is refused as a new credential, and one already in the store is held back, so it never reaches auth.
func TestHashAuthCantRead(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	f := newFixture(t, parse(t, fileConfig), mem)
	good := "$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0c2FsdA$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g"
	for _, h := range []string{
		"$argon2id$v=19$m=0,t=1,p=1$AAAA$AAAA",
		"$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0c2Fsd$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g", // a salt character lost
		"$argon2id$v=19$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0c2FsdA$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc",  // two hash characters lost
		"$argon2id$v=19$m=19456,t=2,p=256$c2FsdHNhbHRzYWx0c2FsdA$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g",
	} {
		if _, err := f.dir.Create(ctx, admin, "p", Input{}, nil, &BasicInput{Username: "p", PasswordHash: h}); kind(err) != KindInvalid {
			t.Errorf("%s: %v", h, err)
		}
	}
	if _, err := f.dir.Create(ctx, admin, "p", Input{}, nil, &BasicInput{Username: "p", PasswordHash: good}); err != nil {
		t.Fatalf("a good hash: %v", err)
	}
	if _, err := f.dir.Create(ctx, admin, "q", Input{}, &TokenInput{Token: "aigw_q"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dir.SetBasic(ctx, admin, "q", BasicInput{Username: "q", PasswordHash: "$argon2id$v=19$m=0,t=1,p=1$AAAA$AAAA"}); kind(err) != KindInvalid {
		t.Errorf("a password set as a bad hash: %v", err)
	}

	// One written by an older aigw, or by hand: held back, and the other clients' changes still go through.
	_, _ = f.st.Clients().Create(ctx, store.Client{Name: "old", Enabled: true, Basic: &store.Basic{Username: "old", PasswordHash: "$argon2id$v=19$m=0,t=1,p=1$AAAA$AAAA"}}, store.AuditEntry{})
	if err := f.dir.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	var held Entry
	for _, e := range f.dir.Entries() {
		if e.Name == "old" {
			held = e
		}
	}
	if held.HeldBack != HeldInvalid {
		t.Errorf("a stored bad hash isn't held back: %+v", held)
	}
	if _, ok := f.dir.Set().Settings("old"); ok {
		t.Error("a client with a bad hash is in force")
	}
}

const fileConfigWithoutClients = `
metrics: { auth: none }
backends:
  - { name: ollama, apis: { openai: { base_url: "http://ollama.example.com/v1" } } }
`

func indent(s string) string {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		b.WriteString("  " + l + "\n")
	}
	return b.String()
}

func TestGenerate(t *testing.T) {
	tok, err := Generate("token")
	if err != nil || !strings.HasPrefix(tok, auth.TokenPrefix) || len(tok) != 48 {
		t.Errorf("token %q %v", tok, err)
	}
	pw, err := Generate("password")
	if err != nil || len(pw) != 43 {
		t.Errorf("password %q %v", pw, err)
	}
	if _, err := Generate("pin"); err == nil {
		t.Error("an unknown kind")
	}
}

// TestRefusedWhileOff: with store.clients off, a change is refused, and counted and logged like any refusal.
func TestRefusedWhileOff(t *testing.T) {
	ctx := context.Background()
	obs := &recorder{actions: map[string]int{}, inForce: map[string]int{}, held: map[string]int{}}
	var logs strings.Builder
	cfg := parse(t, fileConfig)
	st, _, err := memory.Driver{Store: memory.New()}.Open(ctx, store.Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	d, err := New(ctx, Options{
		Config: cfg, Store: st.Clients(), Editable: false, Observer: obs,
		Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: logging.LevelNotice})),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Create(ctx, admin, "x", Input{}, &TokenInput{Token: "aigw_x"}, nil); kind(err) != KindInvalid {
		t.Errorf("a change with store.clients off: %v", err)
	}
	if obs.actions["client_create/invalid"] != 1 {
		t.Errorf("the refusal wasn't counted: %v", obs.actions)
	}
	if !strings.Contains(logs.String(), "ui action") || !strings.Contains(logs.String(), "result=invalid") {
		t.Errorf("the refusal wasn't logged: %s", logs.String())
	}
}
