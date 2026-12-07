package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/Scrin/aigw/internal/api"
)

// TestStreamEndAfterCancel covers a race seen in CI: net/http's transport can report a body read that its context cut
// short as a clean io.EOF. Such an end mustn't count as a complete stream; the cancellation's cause decides.
func TestStreamEndAfterCancel(t *testing.T) {
	for _, c := range []struct {
		name           string
		reqCause       error // the client request's cancellation cause, nil for live
		attemptCause   error // the attempt's own cancellation cause, nil for live (or inherited)
		err            error
		outcome, errTy string
	}{
		{name: "a live stream's end is complete", err: io.EOF, outcome: "ok"},
		{name: "cut at shutdown", reqCause: api.ErrShutdown, err: io.EOF, outcome: "shutdown", errTy: "shutdown"},
		{name: "the client went away", reqCause: context.Canceled, err: io.EOF, outcome: "cancelled", errTy: "cancelled"},
		{name: "the stream went idle", attemptCause: errStreamIdle, err: io.EOF, outcome: "stream_idle_timeout", errTy: "stream_idle_timeout"},
		{name: "the backend dropped it", err: io.ErrUnexpectedEOF, outcome: "upstream_unreachable", errTy: "connection_lost"},
		{name: "a read error at shutdown", reqCause: api.ErrShutdown, err: errors.New("read: connection reset"), outcome: "shutdown", errTy: "shutdown"},
	} {
		t.Run(c.name, func(t *testing.T) {
			reqCtx, cancelReq := context.WithCancelCause(context.Background())
			defer cancelReq(nil)
			attemptCtx, cancelAttempt := context.WithCancelCause(reqCtx)
			defer cancelAttempt(nil)
			if c.reqCause != nil {
				cancelReq(c.reqCause)
			}
			if c.attemptCause != nil {
				cancelAttempt(c.attemptCause)
			}
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(reqCtx)
			call := &call{request: &request{r: r}}
			a := &attempt{resp: &http.Response{Request: r.WithContext(attemptCtx)}, span: trace.SpanFromContext(context.Background())}
			call.endStream(attemptCtx, a, c.err)
			if call.outcome != c.outcome || call.errType != c.errTy {
				t.Errorf("outcome %q (%q), want %q (%q)", call.outcome, call.errType, c.outcome, c.errTy)
			}
		})
	}
}
