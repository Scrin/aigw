package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
)

func audit(action, target string) store.AuditEntry {
	return store.AuditEntry{At: t0, User: "admin", Via: "session", ClientAddress: "192.0.2.1", Action: action, Target: target, Result: "ok", Detail: "{}"}
}

func hash(b byte) string {
	h := []byte("sha256:")
	for range 64 {
		h = append(h, "0123456789abcdef"[b%16])
	}
	return string(h)
}

func runClients(t *testing.T, h Harness) {
	ctx := context.Background()
	d, cfg := h.New(t)
	s, _ := mustOpen(t, d, cfg)
	c := s.Clients()
	if got, rev, err := c.List(ctx); err != nil || len(got) != 0 || rev != 0 {
		t.Fatalf("an empty store: %v %d %v", got, rev, err)
	}
	max := int64(1024)
	sees := false
	a := store.Client{
		Name: "agent", Description: "the CI agent", Enabled: true, Backends: []string{"ollama"}, MaxRequestBody: &max,
		ModelsInclude: []string{"ollama/gemma*", "*/qwen3*"}, ModelsExclude: []string{},
		Spending:     &config.SpendingLimits{Daily: config.Amounts{"EUR": 1, "USD": 1.2}, Monthly: config.Amounts{"EUR": 20}},
		ForwardUsage: "always", SeesCosts: &sees, Created: t0, CreatedBy: "admin", Updated: t0, UpdatedBy: "admin",
		Tokens: []store.Token{{ID: "t1", Hash: hash(1), Label: "ci", Created: t0, CreatedBy: "admin"}},
	}
	created, err := c.Create(ctx, a, audit("client_create", "agent"))
	if err != nil {
		t.Fatal(err)
	}
	if created.Revision != 1 {
		t.Errorf("a new client's revision %d", created.Revision)
	}
	b := store.Client{Name: "batch", Enabled: false, Created: t0, Updated: t0, Basic: &store.Basic{Username: "batch", PasswordHash: "$argon2id$x"}} //nolint:gosec // test data, not a credential
	if _, err := c.Create(ctx, b, audit("client_create", "batch")); err != nil {
		t.Fatal(err)
	}
	for _, dup := range []store.Client{
		{Name: "agent", Created: t0, Updated: t0},
		{Name: "other", Created: t0, Updated: t0, Tokens: []store.Token{{ID: "t9", Hash: hash(1), Created: t0}}},
		{Name: "other", Created: t0, Updated: t0, Basic: &store.Basic{Username: "batch", PasswordHash: "x"}},
	} {
		if _, err := c.Create(ctx, dup, audit("client_create", dup.Name)); !errors.Is(err, store.ErrConflict) {
			t.Errorf("a taken name, token or username: %v", err)
		}
	}
	got, rev, err := c.List(ctx)
	if err != nil || len(got) != 2 || rev != 2 {
		t.Fatalf("list: %d clients, revision %d, %v", len(got), rev, err)
	}
	g := got[0]
	if g.Name != "agent" || g.Description != "the CI agent" || !g.Enabled || len(g.Backends) != 1 || *g.MaxRequestBody != 1024 ||
		g.ForwardUsage != "always" || *g.SeesCosts || len(g.Tokens) != 1 || g.Tokens[0].Hash != hash(1) || !g.Created.Equal(t0) {
		t.Errorf("a client came back as %+v", g)
	}
	// A list and no list stay apart, an empty list included.
	if len(g.ModelsInclude) != 2 || g.ModelsInclude[1] != "*/qwen3*" || g.ModelsExclude == nil || len(g.ModelsExclude) != 0 {
		t.Errorf("model patterns came back as %#v %#v", g.ModelsInclude, g.ModelsExclude)
	}
	if want := a.Spending; !g.Spending.Equal(want) {
		t.Errorf("spending limits came back as %+v", g.Spending)
	}
	if got[1].Spending != nil || got[1].Backends != nil || got[1].MaxRequestBody != nil || got[1].SeesCosts != nil || got[1].Basic == nil || got[1].Enabled ||
		got[1].ModelsInclude != nil || got[1].ModelsExclude != nil {
		t.Errorf("unset fields came back as %+v", got[1])
	}
	// Update: a new token, the right revision; a stale one conflicts; a missing client isn't found.
	g.Tokens = append(g.Tokens, store.Token{ID: "t2", Hash: hash(2), Created: t0.Add(time.Second)})
	g.Updated = t0.Add(time.Second)
	g.ModelsInclude, g.ModelsExclude = nil, []string{"ollama/*-base"}
	g.Spending = &config.SpendingLimits{Weekly: config.Amounts{"USD": 5}}
	updated, err := c.Update(ctx, g, 1, audit("token_add", "agent"))
	if err != nil || updated.Revision != 2 {
		t.Fatalf("update: %+v %v", updated, err)
	}
	if _, err := c.Update(ctx, g, 1, audit("client_update", "agent")); !errors.Is(err, store.ErrConflict) {
		t.Errorf("a stale update: %v", err)
	}
	if _, err := c.Update(ctx, store.Client{Name: "ghost"}, 1, audit("client_update", "ghost")); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("updating a missing client: %v", err)
	}
	g.Tokens = append(g.Tokens, store.Token{ID: "t3", Hash: hash(1), Created: t0})
	if _, err := c.Update(ctx, store.Client{Name: "batch", Created: t0, Updated: t0, Tokens: []store.Token{{ID: "t4", Hash: hash(2), Created: t0}}}, 1, audit("token_add", "batch")); !errors.Is(err, store.ErrConflict) {
		t.Errorf("another client's token: %v", err)
	}
	// Kept across a reopen; deleting takes the tokens with it.
	_ = s.Close()
	s, _ = mustOpen(t, d, cfg)
	defer s.Close()
	c = s.Clients()
	got, _, _ = c.List(ctx)
	if len(got) != 2 || len(got[0].Tokens) != 2 {
		t.Fatalf("after a reopen: %+v", got)
	}
	if got[0].ModelsInclude != nil || len(got[0].ModelsExclude) != 1 || got[0].ModelsExclude[0] != "ollama/*-base" {
		t.Errorf("updated model patterns came back as %#v %#v", got[0].ModelsInclude, got[0].ModelsExclude)
	}
	if want := (&config.SpendingLimits{Weekly: config.Amounts{"USD": 5}}); !got[0].Spending.Equal(want) {
		t.Errorf("updated spending limits came back as %+v", got[0].Spending)
	}
	if err := c.Delete(ctx, "agent", 1, audit("client_delete", "agent")); !errors.Is(err, store.ErrConflict) {
		t.Errorf("a stale delete: %v", err)
	}
	if err := c.Delete(ctx, "agent", 2, audit("client_delete", "agent")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Create(ctx, store.Client{Name: "reuse", Created: t0, Updated: t0, Tokens: []store.Token{{ID: "t1", Hash: hash(1), Created: t0}}}, audit("client_create", "reuse")); err != nil {
		t.Errorf("a deleted client's token wasn't freed: %v", err)
	}
	if rev, _ := c.Revision(ctx); rev != 5 {
		t.Errorf("revision %d after 5 writes", rev)
	}
	// The audit: every write's entry, a refusal's too, newest first, a page at a time; pruning by age.
	if err := c.Record(ctx, store.AuditEntry{At: t0.Add(time.Hour), User: "admin", Action: "client_create", Target: "x", Result: "invalid", Detail: "{}"}); err != nil {
		t.Fatal(err)
	}
	all, err := c.Audit(ctx, store.AuditQuery{Limit: 100})
	if err != nil || len(all) != 6 || all[0].Result != "invalid" || all[len(all)-1].Target != "agent" {
		t.Fatalf("audit: %+v %v", all, err)
	}
	page, _ := c.Audit(ctx, store.AuditQuery{Before: all[1].ID, Limit: 2})
	if len(page) != 2 || page[0].ID != all[2].ID {
		t.Errorf("a page before %d: %+v", all[1].ID, page)
	}
	if n, err := c.PruneAudit(ctx, t0.Add(time.Minute)); err != nil || n != 5 {
		t.Errorf("pruned %d (%v), want 5", n, err)
	}
}
