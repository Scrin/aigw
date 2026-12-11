package webapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Scrin/aigw/internal/auth"
	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/memory"
)

type restoreRecorder struct {
	recorder
	restored, dropped int
}

func (r *restoreRecorder) UIRestored(kind, result string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if kind != "sessions" {
		return
	}
	if result == "restored" {
		r.restored += n
	} else {
		r.dropped += n
	}
}

func memSessions(t *testing.T) store.Sessions {
	t.Helper()
	s, _, err := memory.Driver{Store: memory.New()}.Open(context.Background(), store.Options{Config: config.Default()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s.Sessions()
}

// usersWith is a UI config with alice, whose password hash is pw, and bob.
func usersWith(pw, bobPW string) string {
	return "ui: { enabled: true, auth: { users: [" +
		"{ name: alice, basic: { username: alice, password_hash: \"" + pw + "\" } }, " +
		"{ name: bob, basic: { username: bob, password_hash: \"" + bobPW + "\" } }] } }\n"
}

func TestSessionsKeptAcrossACleanRestart(t *testing.T) {
	ctx := context.Background()
	pw, _ := auth.HashPassword("pw-alice")
	bobPW, _ := auth.HashPassword("pw-bob")
	kept := memSessions(t)

	f1 := newFixture(t, usersWith(pw, bobPW))
	_, stays := f1.login()
	_, leaves := f1.login()
	if code, _, _ := f1.do("POST", "/ui/api/logout", "{}", jsonHeaders, leaves); code != 204 {
		t.Fatalf("logout: %d", code)
	}
	f1.api.SaveSessions(ctx, kept)

	f2 := newFixture(t, usersWith(pw, bobPW))
	f2.clk.Set(f1.clk.Now().Add(time.Minute))
	obs := &restoreRecorder{recorder: recorder{events: map[string]int{}}}
	f2.api.obs = obs
	if err := f2.api.RestoreSessions(ctx, kept); err != nil {
		t.Fatal(err)
	}
	if code, _, body := f2.do("GET", "/ui/api/session", "", nil, stays); code != 200 || !strings.Contains(body, `"user":"alice"`) {
		t.Errorf("a session from before the restart: %d %s", code, body)
	}
	if code, _, _ := f2.do("GET", "/ui/api/session", "", nil, leaves); code != 401 {
		t.Errorf("a session logged out before the shutdown came back: %d", code)
	}
	if obs.restored != 1 {
		t.Errorf("restored %d, want 1", obs.restored)
	}
	// Taken: the store holds nothing now, so a crash from here on keeps nothing.
	if left, _ := kept.Take(ctx, "default"); len(left) != 0 {
		t.Errorf("the store still keeps %d sessions after they were taken", len(left))
	}
}

func TestKeptSessionsDroppedWhenTheyNoLongerHold(t *testing.T) {
	ctx := context.Background()
	pw, _ := auth.HashPassword("pw-alice")
	bobPW, _ := auth.HashPassword("pw-bob")
	newPW, _ := auth.HashPassword("pw-alice-2")
	for _, tc := range []struct {
		name  string
		users string
		after time.Duration
	}{
		{"password changed", usersWith(newPW, bobPW), time.Minute},
		{"user removed", "ui: { enabled: true, auth: { users: [{ name: bob, basic: { username: bob, password_hash: \"" + bobPW + "\" } }] } }\n", time.Minute},
		{"idle too long", usersWith(pw, bobPW), 9 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kept := memSessions(t)
			f1 := newFixture(t, usersWith(pw, bobPW))
			_, c := f1.login()
			f1.api.SaveSessions(ctx, kept)
			f2 := newFixture(t, tc.users)
			f2.clk.Set(f1.clk.Now().Add(tc.after))
			obs := &restoreRecorder{recorder: recorder{events: map[string]int{}}}
			f2.api.obs = obs
			if err := f2.api.RestoreSessions(ctx, kept); err != nil {
				t.Fatal(err)
			}
			if code, _, _ := f2.do("GET", "/ui/api/session", "", nil, c); code != 401 {
				t.Errorf("the session survived: %d", code)
			}
			if obs.dropped != 1 || obs.restored != 0 {
				t.Errorf("restored %d, dropped %d", obs.restored, obs.dropped)
			}
		})
	}
}

func TestKeptSessionsKeepToTheCap(t *testing.T) {
	ctx := context.Background()
	pw, _ := auth.HashPassword("pw-alice")
	bobPW, _ := auth.HashPassword("pw-bob")
	kept := memSessions(t)
	f1 := newFixture(t, usersWith(pw, bobPW))
	_, older := f1.login()
	f1.clk.Advance(time.Second)
	_, newer := f1.login()
	f1.api.SaveSessions(ctx, kept)
	f2 := newFixture(t, strings.Replace(usersWith(pw, bobPW), "auth: {", "auth: { session: { max_sessions: 1 },", 1))
	f2.clk.Set(f1.clk.Now())
	if err := f2.api.RestoreSessions(ctx, kept); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := f2.do("GET", "/ui/api/session", "", nil, newer); code != 200 {
		t.Errorf("the most recently used: %d", code)
	}
	if code, _, _ := f2.do("GET", "/ui/api/session", "", nil, older); code != 401 {
		t.Errorf("past the cap: %d", code)
	}
}
