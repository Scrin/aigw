package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/Scrin/aigw/internal/live"
	"github.com/Scrin/aigw/internal/sse"
)

// Shutdown ends every stream, sending what changed last (aigw shutting down, among it) and then why it ends. The
// server calls it as shutdown begins: a stream never ends by itself, so it would hold the drain for its whole grace.
func (a *API) Shutdown() {
	a.closeOnce.Do(func() {
		if a.o.Hub != nil {
			a.o.Hub.Frame(false)
		}
		close(a.closing)
	})
}

// stream sends the live view as server-sent events: a snapshot, then every frame of changes, and a ping when nothing
// else was sent for ui.stream.ping, until the page goes, its session ends, it falls ui.stream.buffer frames behind,
// or aigw shuts down. Each write has server.write_timeout to complete.
func (a *API) stream(w http.ResponseWriter, r *http.Request, v Viewer) {
	limit := a.cfg.UI.Stream.MaxStreams
	if a.open.Add(1) > int64(limit) {
		a.open.Add(-1)
		a.obs.UIStreamRefused("limit")
		http.Error(w, fmt.Sprintf("%d streams are open, the most there may be (ui.stream.max_streams): close the UI in another tab or browser", limit),
			http.StatusServiceUnavailable)
		return
	}
	defer a.open.Add(-1)
	a.obs.UIStreams(1)
	defer a.obs.UIStreams(-1)
	start := time.Now()
	rc := http.NewResponseController(w)
	// The request has no body: lift the read deadline the server set for one, so it doesn't cut the stream.
	_ = rc.SetReadDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	// nginx buffers responses unless told not to.
	h.Set("X-Accel-Buffering", "no")
	snap, sub := a.o.Hub.Subscribe()
	defer a.o.Hub.Unsubscribe(sub)
	w.WriteHeader(http.StatusOK)
	reason := a.pump(r.Context(), w, rc, v, snap, sub)
	a.obs.UIStreamEnded(reason)
	a.log.DebugContext(r.Context(), "ui stream", "user", v.User, "reason", reason, "duration", time.Since(start))
}

func (a *API) pump(ctx context.Context, w http.ResponseWriter, rc *http.ResponseController, v Viewer, snap live.Frame, sub *live.Sub) string {
	write := func(f live.Frame) error {
		_ = rc.SetWriteDeadline(time.Now().Add(a.cfg.Server.WriteTimeout.D()))
		if _, err := w.Write(f.Data); err != nil {
			return err
		}
		if err := rc.Flush(); err != nil {
			return err
		}
		for _, e := range f.Events {
			a.obs.UIStreamEvent(e.Name, e.Bytes)
		}
		return nil
	}
	failed := endReason
	bye := func(reason string) string {
		_ = write(event("bye", map[string]string{"reason": reason}))
		return reason
	}
	if err := write(snap); err != nil {
		return failed(err)
	}
	every := a.cfg.UI.Stream.Ping.D()
	ping := time.NewTimer(every)
	defer ping.Stop()
	var ended <-chan struct{}
	if v.session != nil {
		ended = v.session.ended
	}
	for {
		select {
		case <-ctx.Done():
			return "client_gone"
		case f := <-sub.Frames():
			if err := write(f); err != nil {
				return failed(err)
			}
			ping.Reset(every)
		case <-sub.Gone():
			return bye("slow")
		case <-ended:
			return bye("session_ended")
		case <-a.closing:
			// What changed last, aigw shutting down among it, goes before the goodbye.
			for drained := false; !drained; {
				select {
				case f := <-sub.Frames():
					if err := write(f); err != nil {
						return failed(err)
					}
				default:
					drained = true
				}
			}
			return bye("shutdown")
		case <-ping.C:
			if v.session != nil && !a.o.Sessions.Touch(v.session) {
				return bye("session_ended")
			}
			if err := write(event("ping", map[string]time.Time{"now": a.o.Clock.Now()})); err != nil {
				return failed(err)
			}
			ping.Reset(every)
		}
	}
}

// endReason is why a stream ended whose write failed: the write didn't complete within server.write_timeout, or the
// page went.
func endReason(err error) string {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return "write_timeout"
	}
	return "client_gone"
}

// event is a frame of one event the stream writes itself.
func event(name string, v any) live.Frame {
	data, _ := json.Marshal(v)
	var b bytes.Buffer
	_ = sse.Write(&b, sse.Event{Name: name, Data: data})
	return live.Frame{Data: b.Bytes(), Events: []live.EventSize{{Name: name, Bytes: b.Len()}}}
}
