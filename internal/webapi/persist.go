package webapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/Scrin/aigw/internal/logging"
	"github.com/Scrin/aigw/internal/store"
)

// Keeping sessions across a clean restart (store.sessions): they're written once, at shutdown, and taken out of the
// store as they're loaded, so the store holds them only while aigw is stopped and a session ended before the
// shutdown can never come back. A crash, or a store that's down at shutdown, loses them: people log in again.

// sessionDocVersion is the kept sessions' format; a new one comes with a schema migration.
const sessionDocVersion = 1

type savedSession struct {
	V       int       `json:"v"`
	User    string    `json:"user"`
	Role    string    `json:"role"`
	FP      string    `json:"fp"`
	Created time.Time `json:"created"`
	Used    time.Time `json:"used"`
}

// fingerprint is a user's credentials as the config has them, hashed: their password hash and token hashes. A kept
// session of a user whose fingerprint changed is dropped at load, so changing a leaked password and restarting still
// ends every session logged in with it.
func (a *API) fingerprint(user string) string {
	for _, u := range a.cfg.UI.Auth.Users {
		if u.Name != user {
			continue
		}
		parts := []string{"basic:"}
		if u.Basic != nil {
			parts[0] += u.Basic.Username + "\x00" + u.Basic.PasswordHash
		}
		tokens := slices.Clone(u.BearerTokenHashes)
		slices.Sort(tokens)
		parts = append(parts, tokens...)
		sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
		return hex.EncodeToString(sum[:])
	}
	return ""
}

// SaveSessions writes the sessions in force to the store, replacing what it kept, at a clean shutdown. A store that's
// down loses them, and the log says how many.
func (a *API) SaveSessions(ctx context.Context, st store.Sessions) {
	s := a.o.Sessions
	s.mu.Lock()
	s.sweepLocked(s.clk.Now())
	out := make([]store.Session, 0, len(s.byID))
	for _, ss := range s.byID {
		doc, _ := json.Marshal(savedSession{V: sessionDocVersion, User: ss.user, Role: ss.role, FP: ss.fp, Created: ss.created, Used: ss.used})
		out = append(out, store.Session{Key: hex.EncodeToString(ss.key[:]), Doc: doc})
	}
	s.mu.Unlock()
	if err := st.Put(ctx, a.cfg.Store.Live.Instance, out); err != nil {
		a.log.Warn("the web UI's sessions weren't kept at shutdown: their users log in again", "err", err, "sessions_lost", len(out))
		return
	}
	a.log.Log(ctx, logging.LevelNotice, "ui sessions kept", "sessions", len(out))
}

// RestoreSessions takes the sessions kept at the last clean shutdown out of the store and puts back those still good:
// within their idle time and lifetime by the current settings, of a user still in the config, with the same role and
// credentials. Past ui.auth.session.max_sessions, the most recently used are kept.
func (a *API) RestoreSessions(ctx context.Context, st store.Sessions) error {
	kept, err := st.Take(ctx, a.cfg.Store.Live.Instance)
	if err != nil {
		return err
	}
	s := a.o.Sessions
	now := s.clk.Now()
	var good []*session
	dropped := 0
	for _, k := range kept {
		var d savedSession
		raw, err := hex.DecodeString(k.Key)
		if err != nil || len(raw) != 32 || json.Unmarshal(k.Doc, &d) != nil || d.V != sessionDocVersion {
			dropped++
			continue
		}
		ss := &session{user: d.User, role: d.Role, fp: d.FP, created: d.Created, used: d.Used, ended: make(chan struct{})}
		copy(ss.key[:], raw)
		if s.expired(ss, now) != "" || d.FP == "" || a.fingerprint(d.User) != d.FP || a.role(d.User) != d.Role || !a.isUser(d.User) {
			dropped++
			continue
		}
		good = append(good, ss)
	}
	slices.SortFunc(good, func(x, y *session) int { return y.used.Compare(x.used) })
	if len(good) > s.max {
		dropped += len(good) - s.max
		good = good[:s.max]
	}
	s.mu.Lock()
	for _, ss := range good {
		s.byID[ss.key] = ss
	}
	s.obs.UISessions(len(s.byID))
	wake := s.wake
	s.mu.Unlock()
	if wake != nil {
		wake()
	}
	a.obs.UIRestored("sessions", "restored", len(good))
	a.obs.UIRestored("sessions", "dropped", dropped)
	if len(kept) > 0 {
		a.log.Log(ctx, logging.LevelNotice, "ui sessions restored", "sessions", len(good), "dropped", dropped)
	}
	return nil
}

func (a *API) isUser(name string) bool {
	for _, u := range a.cfg.UI.Auth.Users {
		if u.Name == name {
			return true
		}
	}
	return false
}
