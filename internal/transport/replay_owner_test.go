package transport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/eventlog"
	"github.com/yurika0211/Noema/internal/protocol"
)

// Hold the original run open after a single durable chunk. CancelTurn sees
// exactly the request run ID, as in the controlled adapter.
type replayStream struct {
	*stubEngine
	original chan engine.RunEvent
}

func (e *replayStream) StartTurn(_ context.Context, r engine.RunRequest) (<-chan engine.RunEvent, error) {
	e.starts.Add(1)
	if r.ClientRequestID == "original" {
		e.original <- engine.RunEvent{Type: engine.EventContent, Content: "partial"}
		return e.original, nil
	}
	ch := make(chan engine.RunEvent, 1)
	ch <- engine.RunEvent{Type: engine.EventDone, Content: "second"}
	close(ch)
	return ch, nil
}

func TestStreamingReplayDoesNotTransferCancellation(t *testing.T) {
	for _, action := range []string{"disconnect", "new-chat", "cancel", "same-socket"} {
		t.Run(action, func(t *testing.T) {
			eng := &replayStream{stubEngine: &stubEngine{cancelled: make(chan string, 8), caps: engine.Capabilities{CancelTurn: true, HostContext: true, ControlledMemory: true}}, original: make(chan engine.RunEvent, 2)}
			srv := &Server{APIKey: "synthetic", Log: eventlog.New(), Engine: eng}
			closed := make(chan struct{}, 2)
			handle := srv.withAuth(srv.routes())
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handle.ServeHTTP(w, r); closed <- struct{}{} }))
			defer ts.Close()
			const sid = "ctx_synthetic"
			open := func() *websocket.Conn {
				t.Helper()
				c := dialWS(t, strings.TrimPrefix(ts.URL, "http://"), "synthetic", sid)
				if readEnv(t, c).Type != protocol.TypeHello {
					t.Fatal("missing hello")
				}
				return c
			}
			send := func(c *websocket.Conn, key string) protocol.Envelope {
				t.Helper()
				if err := c.WriteJSON(protocol.Envelope{Type: protocol.TypeChat, ClientRequestID: key, Payload: eventlog.MustPayload(protocol.ChatPayload{Message: "synthetic"})}); err != nil {
					t.Fatal(err)
				}
				return readEnv(t, c)
			}
			a := open()
			first := send(a, "original")
			if first.Type != protocol.TypeContent || first.RunID == "" {
				t.Fatal(first)
			}
			b := a
			if action != "same-socket" {
				b = open()
			}
			if replay := send(b, "original"); replay.EventID != first.EventID || replay.RunID != first.RunID || eng.starts.Load() != 1 {
				t.Fatalf("not idempotent: %+v", replay)
			}
			switch action {
			case "disconnect":
				_ = b.Close()
				select {
				case <-closed:
				case <-time.After(2 * time.Second):
					t.Fatal("handler did not exit")
				}
			case "new-chat":
				if other := send(b, "second"); other.Type != protocol.TypeDone || other.RunID == first.RunID {
					t.Fatal(other)
				}
			case "cancel":
				if err := b.WriteJSON(protocol.Envelope{Type: protocol.TypeCancel, ClientRequestID: "original"}); err != nil {
					t.Fatal(err)
				}
				if ev := readEnv(t, b); ev.Type != protocol.TypeError || ev.Seq != 0 {
					t.Fatalf("replay client forged a cancellation %+v", ev)
				}
			}
			select {
			case id := <-eng.cancelled:
				t.Fatalf("replay cancelled owner run %q", id)
			default:
			}
			eng.original <- engine.RunEvent{Type: engine.EventDone, Content: "finished"}
			// The native producer closes its channel after the terminal frame.
			// Session erasure must wait for that cleanup before releasing the lease.
			close(eng.original)
			if done := readEnv(t, a); done.Type != protocol.TypeDone || done.RunID != first.RunID {
				t.Fatal(done)
			}
			if frames := srv.Log.ForRequest(sid, "original"); len(frames) != 2 || frames[0].Type != protocol.TypeContent || frames[1].Type != protocol.TypeDone {
				t.Fatalf("polluted replay: %+v", frames)
			}
			if !srv.WaitTurns(2 * time.Second) {
				t.Fatal("stream still running")
			}
		})
	}
}
