package auth

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/observe"
)

type evictions struct {
	observe.Nop
	mu  sync.Mutex
	why map[string]int
}

func (e *evictions) AuthCacheEviction(reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.why == nil {
		e.why = map[string]int{}
	}
	e.why[reason]++
}

func TestSetIdentitiesDisabledAndDropCached(t *testing.T) {
	ctx := context.Background()
	pw, _ := HashPassword("pw-a")
	obs := &evictions{}
	a, err := New(Options{
		Realm: RealmAPI, CacheTTL: time.Hour, CacheSize: 10, Observer: obs, Clock: clock.Real{},
		Identities: []Identity{{Name: "a", TokenHashes: []string{HashToken("aigw_a")}, Basic: &config.Basic{Username: "a", PasswordHash: pw}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	basic := Credential{Scheme: SchemeBasic, Username: "a", Password: "pw-a"}
	token := Credential{Scheme: SchemeBearer, Token: "aigw_a"}
	if o := a.Check(ctx, basic); o.Result != ResultOK {
		t.Fatalf("basic: %+v", o)
	}
	// A new client, b, comes in; a is disabled. A token is refused at once; a password is too, once the cache forgets.
	pwB, _ := HashPassword("pw-b")
	if err := a.SetIdentities([]Identity{
		{Name: "a", TokenHashes: []string{HashToken("aigw_a")}, Basic: &config.Basic{Username: "a", PasswordHash: pw}, Disabled: true},
		{Name: "b", Basic: &config.Basic{Username: "b", PasswordHash: pwB}},
	}); err != nil {
		t.Fatal(err)
	}
	if o := a.Check(ctx, token); o.Result != ResultDisabled || o.OK() {
		t.Errorf("a disabled client's token: %+v", o)
	}
	if o := a.Check(ctx, basic); o.Result != ResultOK || o.Cache != "hit" {
		t.Errorf("before the cache forgets: %+v", o)
	}
	a.DropCached("a")
	if o := a.Check(ctx, basic); o.Result != ResultDisabled || o.Cache != "miss" {
		t.Errorf("a disabled client's password, once forgotten: %+v", o)
	}
	if o := a.Check(ctx, Credential{Scheme: SchemeBasic, Username: "b", Password: "pw-b"}); o.Result != ResultOK || o.Client != "b" {
		t.Errorf("a client added at runtime: %+v", o)
	}
	if obs.why["changed"] != 1 {
		t.Errorf("evictions %v", obs.why)
	}
	if err := a.SetIdentities([]Identity{{Name: "c", TokenHashes: []string{"sha256:nope"}}}); err == nil {
		t.Error("a bad hash was put in force")
	}
	if o := a.Check(ctx, Credential{Scheme: SchemeBasic, Username: "b", Password: "pw-b"}); o.Result != ResultOK {
		t.Errorf("a refused swap changed the table: %+v", o)
	}
}

func TestHashPasswordUnderTheBound(t *testing.T) {
	a, _ := New(Options{Realm: RealmAPI, Concurrency: 1, Clock: clock.Real{}})
	h, err := a.HashPassword(context.Background(), "secret")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseHash(h)
	if err != nil || !parsed.Verify("secret") {
		t.Errorf("hash %q: %v", h, err)
	}
	a.sem <- struct{}{} // the only slot, taken
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := a.HashPassword(ctx, "secret"); err == nil {
		t.Error("hashed without a slot")
	}
}

// TestSwapWhileChecking swaps identities while requests check, for the race detector.
func TestSwapWhileChecking(t *testing.T) {
	a, _ := New(Options{Realm: RealmAPI, Clock: clock.Real{}, Identities: []Identity{{Name: "a", TokenHashes: []string{HashToken("aigw_a")}}}})
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if i == 0 {
					_ = a.SetIdentities([]Identity{{Name: "a", TokenHashes: []string{HashToken("aigw_a")}}})
					continue
				}
				if o := a.Check(context.Background(), Credential{Scheme: SchemeBearer, Token: "aigw_a"}); o.Result != ResultOK {
					t.Errorf("%+v", o)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestOneBadIdentityFailsClosed: an identity whose hash auth can't read is left out, and the rest go in force anyway,
// so a revoked token stops working even when the same change carries a bad hash.
func TestOneBadIdentityFailsClosed(t *testing.T) {
	ctx := context.Background()
	pw, _ := HashPassword("pw")
	a, err := New(Options{Realm: RealmAPI, Clock: clock.Real{}, Identities: []Identity{
		{Name: "victim", TokenHashes: []string{HashToken("aigw_leaked")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	err = a.SetIdentities([]Identity{
		{Name: "victim", TokenHashes: []string{HashToken("aigw_new")}},
		{Name: "bad", Basic: &config.Basic{Username: "bad", PasswordHash: "$argon2id$v=19$m=0,t=1,p=1$AAAA$AAAA"}},
		{Name: "fine", Basic: &config.Basic{Username: "fine", PasswordHash: pw}},
	})
	if err == nil {
		t.Fatal("a bad hash wasn't reported")
	}
	for _, c := range []struct {
		cred Credential
		want string
	}{
		{Credential{Scheme: SchemeBearer, Token: "aigw_leaked"}, ResultUnknown},
		{Credential{Scheme: SchemeBearer, Token: "aigw_new"}, ResultOK},
		{Credential{Scheme: SchemeBasic, Username: "bad", Password: "x"}, ResultUnknown},
		{Credential{Scheme: SchemeBasic, Username: "fine", Password: "pw"}, ResultOK},
	} {
		if o := a.Check(ctx, c.cred); o.Result != c.want {
			t.Errorf("%+v: %s, want %s", c.cred, o.Result, c.want)
		}
	}
	// At startup, the same bad hash stops aigw.
	if _, err := New(Options{Realm: RealmAPI, Clock: clock.Real{}, Identities: []Identity{
		{Name: "bad", Basic: &config.Basic{Username: "bad", PasswordHash: "$argon2id$v=19$m=0,t=1,p=1$AAAA$AAAA"}},
	}}); err == nil {
		t.Error("a bad hash at startup was taken")
	}
}
