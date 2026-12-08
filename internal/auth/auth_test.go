package auth

import (
	"context"
	"encoding/base64"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

type recorder struct {
	observe.Nop
	mu       sync.Mutex
	attempts []string
	lookups  []bool
	evicted  []string
	checks   int
	waiting  int
}

func (r *recorder) AuthAttempt(realm, scheme, result string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts = append(r.attempts, realm+"/"+scheme+"/"+result)
}
func (r *recorder) AuthCacheLookup(hit bool)        { r.lookups = append(r.lookups, hit) }
func (r *recorder) AuthCacheEviction(reason string) { r.evicted = append(r.evicted, reason) }
func (r *recorder) PasswordCheck(time.Duration, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checks++
}

func (r *recorder) PasswordChecksWaiting(d int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waiting += d
}

func basicHeader(u, p string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(u+":"+p))
}

func newTestAuth(t *testing.T, o Options) (*Authenticator, *recorder) {
	t.Helper()
	pw, err := HashPassword("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	o.Realm = RealmAPI
	o.Identities = append(o.Identities,
		Identity{Name: "agent", TokenHashes: []string{HashToken("aigw_token1")}},
		Identity{Name: "ui", Basic: &config.Basic{Username: "ui", PasswordHash: pw}},
	)
	o.Observer = rec
	a, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return a, rec
}

func TestFromAuthorization(t *testing.T) {
	cases := map[string]Credential{
		"":                      {},
		"Bearer abc":            {Scheme: SchemeBearer, Token: "abc"},
		"bearer   abc ":         {Scheme: SchemeBearer, Token: "abc"},
		"Bearer":                {Scheme: SchemeBearer, Malformed: true},
		basicHeader("u", "p:q"): {Scheme: SchemeBasic, Username: "u", Password: "p:q"},
		"Basic !!!":             {Scheme: SchemeBasic, Malformed: true},
		"Basic " + base64.StdEncoding.EncodeToString([]byte("nocolon")): {Scheme: SchemeBasic, Malformed: true},
		"Digest x": {Unsupported: "Digest"},
	}
	for h, want := range cases {
		if got := FromAuthorization(h); got != want {
			t.Errorf("%q: %+v, want %+v", h, got, want)
		}
	}
}

func TestCheck(t *testing.T) {
	a, rec := newTestAuth(t, Options{})
	ctx := context.Background()
	cases := []struct {
		header, client, result string
	}{
		{"Bearer aigw_token1", "agent", ResultOK},
		{"Bearer aigw_wrong", "", ResultUnknown},
		{basicHeader("ui", "hunter2"), "ui", ResultOK},
		{basicHeader("ui", "wrong"), "", ResultWrongSecret},
		{basicHeader("nobody", "hunter2"), "", ResultUnknown},
		{"", "", ResultMissing},
		{"Bearer", "", ResultMalformed},
		{"Digest x", "", ResultUnsupported},
	}
	for _, c := range cases {
		o := a.Check(ctx, FromAuthorization(c.header))
		if o.Client != c.client || o.Result != c.result {
			t.Errorf("%q: %+v, want client %q result %q", c.header, o, c.client, c.result)
		}
	}
	if len(rec.attempts) != len(cases) || rec.attempts[0] != "api/bearer/ok" || rec.attempts[5] != "api/none/missing" {
		t.Errorf("attempts: %v", rec.attempts)
	}
	if rec.waiting != 0 {
		t.Errorf("waiting gauge left at %d", rec.waiting)
	}
}

func TestCacheHitsAndExpires(t *testing.T) {
	clk := clock.NewManual(time.Unix(1_000_000, 0))
	a, rec := newTestAuth(t, Options{CacheTTL: 5 * time.Minute, CacheSize: 10, Clock: clk})
	ctx := context.Background()
	h := FromAuthorization(basicHeader("ui", "hunter2"))
	if o := a.Check(ctx, h); o.Cache != "miss" || o.Result != ResultOK {
		t.Fatalf("first: %+v", o)
	}
	if o := a.Check(ctx, h); o.Cache != "hit" || o.Client != "ui" {
		t.Fatalf("second: %+v", o)
	}
	if rec.checks != 1 {
		t.Errorf("argon2id ran %d times", rec.checks)
	}
	// A wrong password never hits the cache, even right after a success.
	if o := a.Check(ctx, FromAuthorization(basicHeader("ui", "nope"))); o.Result != ResultWrongSecret {
		t.Errorf("wrong password: %+v", o)
	}
	clk.Advance(5 * time.Minute)
	if o := a.Check(ctx, h); o.Cache != "miss" || o.Result != ResultOK {
		t.Errorf("after expiry: %+v", o)
	}
	if len(rec.evicted) != 1 || rec.evicted[0] != "expired" {
		t.Errorf("evictions: %v", rec.evicted)
	}
}

func TestCacheCapacity(t *testing.T) {
	clk := clock.NewManual(time.Unix(0, 0))
	rec := &recorder{}
	c := newCache(2, time.Hour, clk, rec)
	c.put([32]byte{1}, "a")
	c.put([32]byte{2}, "b")
	c.get([32]byte{1}) // 1 is now the most recently used
	c.put([32]byte{3}, "c")
	if _, ok := c.get([32]byte{2}); ok {
		t.Error("the least recently used entry survived")
	}
	if _, ok := c.get([32]byte{1}); !ok {
		t.Error("a recently used entry was dropped")
	}
	if len(rec.evicted) != 1 || rec.evicted[0] != "capacity" {
		t.Errorf("evictions: %v", rec.evicted)
	}
}

func TestAnonymous(t *testing.T) {
	a, _ := newTestAuth(t, Options{Anonymous: "guest"})
	ctx := context.Background()
	if o := a.Check(ctx, Credential{}); o.Client != "guest" || o.Result != ResultAnonymous || !o.OK() {
		t.Errorf("no credentials: %+v", o)
	}
	// A wrong credential is still refused rather than falling back to anonymous.
	if o := a.Check(ctx, FromAuthorization("Bearer aigw_wrong")); o.OK() {
		t.Errorf("wrong credential: %+v", o)
	}
	if o := a.Check(ctx, FromAuthorization("Bearer")); o.OK() {
		t.Errorf("malformed credential: %+v", o)
	}
}

func TestOpen(t *testing.T) {
	a, err := New(Options{Realm: RealmMetrics, Open: true})
	if err != nil {
		t.Fatal(err)
	}
	if o := a.Check(context.Background(), Credential{}); !o.OK() {
		t.Errorf("%+v", o)
	}
}

func TestConcurrencyBoundGivesUpWithTheRequest(t *testing.T) {
	a, rec := newTestAuth(t, Options{Concurrency: 1, Queue: 1})
	a.sem <- struct{}{} // the only slot is taken
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	o := a.Check(ctx, FromAuthorization(basicHeader("ui", "hunter2")))
	if o.OK() {
		t.Errorf("checked without a slot: %+v", o)
	}
	if rec.checks != 0 || rec.waiting != 0 {
		t.Errorf("checks %d, waiting %d", rec.checks, rec.waiting)
	}
}

func TestHashes(t *testing.T) {
	tok, h, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) < 40 || tok[:5] != TokenPrefix || HashToken(tok) != h {
		t.Errorf("token %q hash %q", tok, h)
	}
	if _, err := ParseTokenHash(h); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"sha256:zz", "md5:00", "sha256:" + "00"} {
		if _, err := ParseTokenHash(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	pw, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseHash(pw)
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.Verify("correct horse") || parsed.Verify("wrong horse") || parsed.String() != pw {
		t.Error("verify")
	}
	for _, bad := range []string{"$argon2i$v=19$m=1,t=1,p=1$AA$AA", "$argon2id$v=18$m=1,t=1,p=1$AA$AA", "$argon2id$v=19$m=0,t=1,p=1$AA$AA", "plain"} {
		if _, err := ParseHash(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestQueueBoundTurnsAway(t *testing.T) {
	a, rec := newTestAuth(t, Options{Concurrency: 1, Queue: 1})
	a.sem <- struct{}{} // the only slot is taken
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	waiting := make(chan Outcome)
	go func() { waiting <- a.Check(ctx, FromAuthorization(basicHeader("ui", "hunter2"))) }()
	for a.waiting.Load() != 1 {
		time.Sleep(time.Millisecond)
	}
	// One check waits; the next is turned away at once, instead of queuing without bound.
	if o := a.Check(context.Background(), FromAuthorization(basicHeader("ui", "hunter2"))); o.Result != ResultBusy {
		t.Errorf("past the queue: %+v", o)
	}
	<-a.sem
	if o := <-waiting; !o.OK() {
		t.Errorf("the waiting check, once a slot freed: %+v", o)
	}
	rec.mu.Lock()
	busy := slices.Contains(rec.attempts, "api/basic/busy")
	rec.mu.Unlock()
	if !busy {
		t.Errorf("busy not counted: %v", rec.attempts)
	}
	// Bearer tokens never wait.
	b, _ := newTestAuth(t, Options{Concurrency: 1})
	b.sem <- struct{}{}
	if o := b.Check(context.Background(), FromAuthorization("Bearer aigw_token1")); !o.OK() {
		t.Errorf("bearer behind a full queue: %+v", o)
	}
}
