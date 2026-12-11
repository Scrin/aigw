package webapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"

	"github.com/Scrin/aigw/internal/clock"
	"github.com/Scrin/aigw/internal/observe"
)

// session is one login. Its ID is known only to the browser; the server keeps its SHA-256.
type session struct {
	key        [32]byte
	user, role string
	// fp is the user's credentials as the config had them at login, hashed: a session kept across a restart is
	// dropped if they changed.
	fp      string
	created time.Time
	used    time.Time
	// ended is closed when the session ends, so what it holds open (the UI's streams) can end with it.
	ended chan struct{}
}

// Sessions are the logins in force, held in memory: a restart logs everyone out. A session ends when it's been idle
// for idle, when it's lived for lifetime, at logout, or when max are open and a newer one needs the room.
type Sessions struct {
	clk            clock.Clock
	obs            observe.UI
	idle, lifetime time.Duration
	max            int

	mu   sync.Mutex
	byID map[[32]byte]*session
	// wake interrupts the janitor's wait, for a session that may end sooner than the one it waits for.
	wake context.CancelFunc
}

// NewSessions makes an empty store.
func NewSessions(clk clock.Clock, obs observe.UI, idle, lifetime time.Duration, maxSessions int) *Sessions {
	return &Sessions{clk: clk, obs: obs, idle: idle, lifetime: lifetime, max: maxSessions, byID: map[[32]byte]*session{}}
}

func keyOf(id string) [32]byte { return sha256.Sum256([]byte(id)) }

// Create starts a session for a user, whose credentials have the fingerprint fp, and returns its ID, the cookie's
// value: 32 random bytes.
func (s *Sessions) Create(user, role, fp string) (string, *session) {
	var b [32]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read doesn't fail
	id := base64.RawURLEncoding.EncodeToString(b[:])
	now := s.clk.Now()
	ss := &session{key: keyOf(id), user: user, role: role, fp: fp, created: now, used: now, ended: make(chan struct{})}
	s.mu.Lock()
	s.sweepLocked(now)
	for len(s.byID) >= s.max {
		var oldest *session
		for _, o := range s.byID {
			if oldest == nil || o.used.Before(oldest.used) {
				oldest = o
			}
		}
		s.endLocked(oldest, "capacity")
	}
	s.byID[ss.key] = ss
	s.obs.UISessions(len(s.byID))
	wake := s.wake
	s.mu.Unlock()
	if wake != nil {
		wake()
	}
	return id, ss
}

// Lookup finds the session an ID names, if it's still in force, and counts this as its use.
func (s *Sessions) Lookup(id string) (*session, bool) {
	now := s.clk.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, ok := s.byID[keyOf(id)]
	if !ok {
		return nil, false
	}
	if reason := s.expired(ss, now); reason != "" {
		s.endLocked(ss, reason)
		s.obs.UISessions(len(s.byID))
		return nil, false
	}
	ss.used = now
	return ss, true
}

// Touch counts a use of a session that's being held, such as by an open stream, and reports whether it's still in
// force.
func (s *Sessions) Touch(ss *session) bool {
	now := s.clk.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID[ss.key] != ss {
		return false
	}
	if reason := s.expired(ss, now); reason != "" {
		s.endLocked(ss, reason)
		s.obs.UISessions(len(s.byID))
		return false
	}
	ss.used = now
	return true
}

// End ends a session for a reason from observe.UISessionEndReasons.
func (s *Sessions) End(ss *session, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byID[ss.key] != ss {
		return
	}
	s.endLocked(ss, reason)
	s.obs.UISessions(len(s.byID))
}

// Len is the number of sessions in force.
func (s *Sessions) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byID)
}

// Sweep ends every session that has expired.
func (s *Sessions) Sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(s.clk.Now())
}

// Run ends sessions as they expire, until ctx is done, so the sessions gauge drops when a session ends rather than
// when someone next uses the UI.
func (s *Sessions) Run(ctx context.Context) {
	for ctx.Err() == nil {
		wctx, cancel := context.WithCancel(ctx)
		s.mu.Lock()
		s.wake = cancel
		next, ok := s.nextExpiry()
		s.mu.Unlock()
		if ok {
			_ = s.clk.Sleep(wctx, next.Sub(s.clk.Now()))
		} else {
			<-wctx.Done()
		}
		cancel()
		s.Sweep()
	}
}

func (s *Sessions) expired(ss *session, now time.Time) string {
	switch {
	case now.Sub(ss.created) >= s.lifetime:
		return "lifetime"
	case now.Sub(ss.used) >= s.idle:
		return "idle"
	}
	return ""
}

func (s *Sessions) nextExpiry() (time.Time, bool) {
	var next time.Time
	for _, ss := range s.byID {
		at := ss.used.Add(s.idle)
		if end := ss.created.Add(s.lifetime); end.Before(at) {
			at = end
		}
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next, !next.IsZero()
}

func (s *Sessions) sweepLocked(now time.Time) {
	n := len(s.byID)
	for _, ss := range s.byID {
		if reason := s.expired(ss, now); reason != "" {
			s.endLocked(ss, reason)
		}
	}
	if len(s.byID) != n {
		s.obs.UISessions(len(s.byID))
	}
}

func (s *Sessions) endLocked(ss *session, reason string) {
	delete(s.byID, ss.key)
	close(ss.ended)
	s.obs.UISessionEnded(reason)
}
