package auth

import (
	"container/list"
	"sync"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/observe"
)

// cache remembers successful Basic-auth checks for a while, keyed by a SHA-256 of the presented credentials, so a
// request doesn't pay for argon2id each time. It holds at most size entries, dropping the least recently used.
type cache struct {
	mu      sync.Mutex
	size    int
	ttl     time.Duration
	clk     clock.Clock
	obs     observe.Auth
	order   *list.List // front is the most recently used
	entries map[[32]byte]*list.Element
}

type cacheEntry struct {
	key     [32]byte
	client  string
	expires time.Time
}

func newCache(size int, ttl time.Duration, clk clock.Clock, obs observe.Auth) *cache {
	return &cache{size: size, ttl: ttl, clk: clk, obs: obs, order: list.New(), entries: map[[32]byte]*list.Element{}}
}

func (c *cache) get(key [32]byte) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		c.obs.AuthCacheLookup(false)
		return "", false
	}
	e := el.Value.(*cacheEntry)
	if !c.clk.Now().Before(e.expires) {
		c.remove(el, "expired")
		c.obs.AuthCacheLookup(false)
		return "", false
	}
	c.order.MoveToFront(el)
	c.obs.AuthCacheLookup(true)
	return e.client, true
}

func (c *cache) put(key [32]byte, client string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[key]; ok {
		e := el.Value.(*cacheEntry)
		e.client, e.expires = client, c.clk.Now().Add(c.ttl)
		c.order.MoveToFront(el)
		return
	}
	for c.order.Len() >= c.size {
		oldest := c.order.Back()
		reason := "capacity"
		if !c.clk.Now().Before(oldest.Value.(*cacheEntry).expires) {
			reason = "expired"
		}
		c.remove(oldest, reason)
	}
	c.entries[key] = c.order.PushFront(&cacheEntry{key: key, client: client, expires: c.clk.Now().Add(c.ttl)})
	c.obs.AuthCacheEntries(c.order.Len())
}

func (c *cache) remove(el *list.Element, reason string) {
	delete(c.entries, el.Value.(*cacheEntry).key)
	c.order.Remove(el)
	c.obs.AuthCacheEviction(reason)
	c.obs.AuthCacheEntries(c.order.Len())
}

// dropClients removes the entries of clients whose credentials changed, counted as changed.
func (c *cache) dropClients(clients []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	drop := map[string]bool{}
	for _, n := range clients {
		drop[n] = true
	}
	for el := c.order.Front(); el != nil; {
		next := el.Next()
		if drop[el.Value.(*cacheEntry).client] {
			c.remove(el, "changed")
		}
		el = next
	}
}
