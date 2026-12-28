package transport

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	noemaweb "github.com/yurika0211/Noema/apps/web"
	"github.com/yurika0211/Noema/internal/approval"
	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/estuary"
	"github.com/yurika0211/Noema/internal/eventlog"
	"github.com/yurika0211/Noema/internal/observe"
	"github.com/yurika0211/Noema/internal/protocol"
	"github.com/yurika0211/Noema/internal/revocation"
)

const maxFrameBytes = 8_000_000

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     browserOrigin,
	Subprotocols:    []string{protocol.Version},
}

type Server struct {
	Avatar        http.Handler
	OnErase       func(string) error
	Stories       *approval.Service
	Calls         http.Handler
	Addr          string
	APIKey        string
	CharacterID   string
	Engine        engine.Engine
	Log           *eventlog.Store
	Ledger        *estuary.Ledger
	Observe       *observe.Logger
	Activity      http.Handler
	Decisions     http.Handler
	Relationship  func() string
	OnSessionChat func(id, session string, at time.Time) error
	OnChat        func(eventID string, at time.Time) error
	Probe         bool

	mu      sync.Mutex
	httpSrv *http.Server
	ready   chan struct{}

	// turns 是还没结束的 forward。测试用来等日志写完，不靠 sleep。
	turns sync.WaitGroup
}

func (s *Server) ListenAndServe() error {
	if s.Log == nil {
		s.Log = eventlog.New()
	}

	if s.CharacterID == "" {
		s.CharacterID = "hiori"
	}
	ready := s.readyCh()
	mux := s.routes()

	srv := &http.Server{
		Addr:              s.Addr,
		Handler:           s.withAuth(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	s.mu.Lock()
	s.httpSrv = srv
	s.mu.Unlock()

	ln, err := net.Listen("tcp", s.Addr)
	if err != nil {
		select {
		case <-ready:
		default:
			close(ready)
		}
		return err
	}
	s.mu.Lock()
	s.Addr = ln.Addr().String()
	s.mu.Unlock()
	select {
	case <-ready:
	default:
		close(ready)
	}
	return srv.Serve(ln)
}

func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/v1/capabilities", s.handleCapabilities)
	mux.HandleFunc("/v1/ws", s.handleWS)
	if s.Ledger != nil {
		s.registerErasure(mux)
		mux.Handle("/v1/inspector/", http.StripPrefix("/v1/inspector", estuary.Inspector(s.Ledger)))
	}
	if s.Avatar != nil {
		mux.Handle("/v1/avatar/", http.StripPrefix("/v1/avatar", s.Avatar))
	}
	if s.Stories != nil {
		mux.Handle("/v1/approval/", http.StripPrefix("/v1/approval", s.Stories.Handler()))
	}
	if s.Calls != nil {
		mux.Handle("/v1/calls/", http.StripPrefix("/v1/calls", s.Calls))
	}
	if s.Activity != nil {
		mux.Handle("/v1/activity/", http.StripPrefix("/v1/activity", s.Activity))
	}
	if s.Decisions != nil {
		mux.Handle("/v1/decisions/", http.StripPrefix("/v1/decisions", s.Decisions))
	}
	mux.Handle("/", noemaweb.Handler())
	return mux
}

func (s *Server) readyCh() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready == nil {
		s.ready = make(chan struct{})
	}
	return s.ready
}

func (s *Server) WaitReady(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.readyCh():
		return nil
	}
}

func (s *Server) Close() error {
	s.mu.Lock()
	srv := s.httpSrv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

func (s *Server) ListenAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Addr
}

// withAuth 保护 /v1/*。没有配置 NOEMA_BIND_KEY 时一律 401，而不是放行：
// loopback 开发也必须设 key，否则真机走 LAN 时同一进程就是裸接口。
// /healthz 不鉴权，只用来探活。
func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || !strings.HasPrefix(r.URL.Path, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		want := strings.TrimSpace(s.APIKey)
		if want == "" {
			http.Error(w, "unauthorized: NOEMA_BIND_KEY is not configured", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		got := bindCredential(r)
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func (s *Server) handleCapabilities(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.Engine.Capabilities())
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	raw, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn := newConn(raw)
	defer conn.Close()
	conn.inner.SetReadLimit(maxFrameBytes)
	_ = conn.inner.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.inner.SetPongHandler(func(string) error {
		return conn.inner.SetReadDeadline(time.Now().Add(90 * time.Second))
	})

	sessionID := strings.TrimSpace(r.URL.Query().Get("session"))
	if sessionID == "" {
		id, err := s.Engine.NewSession(r.Context())
		if err != nil {
			_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypeError, Payload: eventlog.MustPayload(protocol.ErrorPayload{Error: err.Error()})})
			return
		}
		sessionID = id
	}

	release, err := s.Log.AcquireSession(sessionID)
	if err != nil {
		reason := "session unavailable"
		if errors.Is(err, revocation.ErrRevoked) {
			reason = "session revoked"
		}
		_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypeError, SessionID: sessionID, Payload: eventlog.MustPayload(protocol.ErrorPayload{Error: reason})})
		return
	}
	defer release()

	helloPayload, _ := json.Marshal(protocol.HelloPayload{
		SessionID:    sessionID,
		CharacterID:  s.CharacterID,
		Capabilities: eventlog.MustPayload(s.Engine.Capabilities()),
	})
	_ = writeJSON(conn, protocol.Envelope{
		Type:        protocol.TypeHello,
		CharacterID: s.CharacterID,
		SessionID:   sessionID,
		Payload:     helloPayload,
	})

	// Only this socket's read loop changes ownership. A replay can read a
	// different socket's events, but never inherits its cancellation handle.
	var runID, requestID string
	var cancel context.CancelFunc
	stopTurn := func() {
		if cancel != nil {
			cancel()
			_ = s.Engine.CancelTurn(context.Background(), runID)
			cancel, runID, requestID = nil, "", ""
		}
	}
	defer stopTurn()

	for {
		_, data, err := conn.inner.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.inner.SetReadDeadline(time.Now().Add(90 * time.Second))
		if len(data) > maxFrameBytes {
			continue
		}
		var env protocol.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypeError, Payload: eventlog.MustPayload(protocol.ErrorPayload{Error: "invalid json"})})
			continue
		}
		switch env.Type {
		case protocol.TypePing:
			_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypePong, SessionID: sessionID})
		case protocol.TypeReplay:
			s.replay(conn, sessionID, env)
		case protocol.TypeCancel:
			if cancel == nil || (env.ClientRequestID != "" && env.ClientRequestID != requestID) {
				// This response is local to the caller. A false cancellation
				// must never become a terminal event in the owner's replay.
				_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypeError, SessionID: sessionID, ClientRequestID: env.ClientRequestID, Payload: eventlog.MustPayload(protocol.ErrorPayload{Error: "no matching turn on this connection"})})
				continue
			}
			stopTurn()
			out, _ := s.Log.Append(sessionID, protocol.Envelope{
				Type:            protocol.TypeCancelled,
				SessionID:       sessionID,
				ClientRequestID: env.ClientRequestID,
				CharacterID:     s.CharacterID,
			})
			_ = writeJSON(conn, out)
		case protocol.TypeChat:
			if s.Probe {
				_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypeError, SessionID: sessionID, ClientRequestID: env.ClientRequestID, Payload: eventlog.MustPayload(protocol.ErrorPayload{Error: "probe mode: model turns disabled"})})
				continue
			}
			turnCtx, turnCancel := context.WithCancel(r.Context())
			id, err := s.startChat(turnCtx, conn, sessionID, env, stopTurn)
			if err != nil {
				turnCancel()
				out, _ := s.Log.Append(sessionID, protocol.Envelope{
					Type:            protocol.TypeError,
					SessionID:       sessionID,
					ClientRequestID: env.ClientRequestID,
					CharacterID:     s.CharacterID,
					Payload:         eventlog.MustPayload(protocol.ErrorPayload{Error: err.Error()}),
				})
				_ = writeJSON(conn, out)
				continue
			}
			if id == "" {
				turnCancel()
				continue
			}
			cancel, runID, requestID = turnCancel, id, env.ClientRequestID
		default:
			_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypeError, Payload: eventlog.MustPayload(protocol.ErrorPayload{Error: "unknown type"})})
		}
	}
}

// replay 只读地把 last_seq 之后的事件推给客户端。
// replay_complete 是控制帧，不落盘也不占 seq：重连不该改写事件日志。
func (s *Server) replay(conn *wsConn, sessionID string, env protocol.Envelope) {
	var body protocol.ReplayPayload
	if len(env.Payload) > 0 && json.Unmarshal(env.Payload, &body) != nil || body.LastSeq < 0 {
		_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypeError, Payload: eventlog.MustPayload(protocol.ErrorPayload{Error: "invalid replay cursor"})})
		return
	}
	events, cursor, err := s.Log.Snapshot(sessionID, body.LastSeq)
	if err != nil {
		_ = writeJSON(conn, protocol.Envelope{Type: protocol.TypeError, Payload: eventlog.MustPayload(protocol.ErrorPayload{Error: "event log unavailable"})})
		return
	}
	for _, ev := range events {
		if writeJSON(conn, ev) != nil {
			return
		}
	}
	_ = writeJSON(conn, protocol.Envelope{
		Protocol:    protocol.Version,
		Type:        protocol.TypeReplayComplete,
		SessionID:   sessionID,
		CharacterID: s.CharacterID,
		CreatedAt:   time.Now().UTC(),
		Payload:     eventlog.MustPayload(map[string]int64{"last_seq": cursor}),
	})
}

// startChat returns a run ID only for a newly started, locally owned turn.
func (s *Server) startChat(ctx context.Context, conn *wsConn, sessionID string, env protocol.Envelope, stopPrevious func()) (string, error) {
	var body protocol.ChatPayload
	if err := json.Unmarshal(env.Payload, &body); err != nil {
		return "", fmt.Errorf("%w: chat payload", engine.ErrInvalidRequest)
	}
	message := strings.TrimSpace(body.Message)
	if message == "" {
		return "", fmt.Errorf("%w: empty message", engine.ErrInvalidRequest)
	}
	body.Message = message
	host, err := s.hostContext(body.Domain, body.Memory)
	if err != nil {
		return "", err
	}
	if body.DraftStory && (s.Stories == nil || body.Domain != estuary.Scene || env.ClientRequestID == "") {
		return "", engine.ErrInvalidRequest
	}
	runID, replay, err := s.Log.BeginRun("local", sessionID, env.ClientRequestID, inputIdentity(body))
	if err != nil {
		return "", err
	}
	if replay {
		turn := s.Observe.Start(protocol.Version, sessionID, runID, env.ClientRequestID)
		n := 0
		for _, ev := range s.Log.ForRequest(sessionID, env.ClientRequestID) {
			raw, err := ev.Bytes()
			if err == nil {
				n += len(raw)
			}
			_ = writeJSON(conn, ev)
		}
		s.Observe.AddBytes(turn, n)
		s.Observe.Finish(turn, "replay", "")
		return "", nil
	}
	var base string
	if body.DraftStory {
		base, err = s.Stories.BaseSHA256()
		if err != nil {
			return "", errors.New("story unavailable")
		}
	}
	release, err := s.Log.AcquireSession(sessionID)
	if err != nil {
		return "", err
	}
	// Even a same-socket retransmission must not cancel its original stream.
	stopPrevious()
	events, err := s.Engine.StartTurn(ctx, engine.RunRequest{
		HostContext: host, RunID: runID,
		OwnerID:         "local",
		CharacterID:     s.CharacterID,
		SessionID:       sessionID,
		Message:         message,
		ClientRequestID: env.ClientRequestID,
	})
	if err != nil {
		release()
		turn := s.Observe.Start(protocol.Version, sessionID, runID, env.ClientRequestID)
		s.Observe.Finish(turn, "error", errClass(err))
		return "", err
	}
	s.turns.Add(1)
	go func() {
		defer s.turns.Done()
		defer release()
		// Keep the session lease through cancellation and native cleanup.
		defer func() {
			for range events {
			}
		}()
		s.forward(ctx, conn, sessionID, runID, env.ClientRequestID, body, base, events)
	}()
	return runID, nil
}

// WaitTurns 等到已经启动的 forward 都返回。超时返回 false。
func (s *Server) WaitTurns(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		s.turns.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func errClass(err error) string {
	switch {
	case err == nil:
		return "-"
	case errors.Is(err, engine.ErrInvalidRequest):
		return "invalid_request"
	case errors.Is(err, engine.ErrUnsupported):
		return "unsupported"
	case errors.Is(err, engine.ErrNotFound):
		return "not_found"
	default:
		return "turn_failed"
	}
}

func (s *Server) forward(ctx context.Context, conn *wsConn, sessionID, runID, clientRequestID string, body protocol.ChatPayload, base string, events <-chan engine.RunEvent) {
	turn := s.Observe.Start(protocol.Version, sessionID, runID, clientRequestID)
	status := "cancelled"
	class := "cancelled"
	var assistant strings.Builder
	for {
		select {
		case <-ctx.Done():
			s.Observe.Finish(turn, status, class)
			return
		case ev, ok := <-events:
			if !ok || ctx.Err() != nil {
				s.Observe.Finish(turn, status, class)
				return
			}
			out := protocol.Envelope{
				Type:            string(ev.Type),
				RunID:           runID,
				ClientRequestID: clientRequestID,
				SessionID:       sessionID,
				CharacterID:     s.CharacterID,
			}
			visible := 0
			switch ev.Type {
			case engine.EventContent:
				visible = len(ev.Content)
				assistant.WriteString(ev.Content)
				out.Payload = eventlog.MustPayload(protocol.ContentPayload{Text: ev.Content})
			case engine.EventDone:
				visible = len(ev.Content)
				if visible > 0 {
					s.Observe.FirstByte(turn, visible)
				}
				assistantText := mergeAssistant(assistant.String(), ev.Content)
				out.Payload = eventlog.MustPayload(protocol.ContentPayload{Text: ev.Content})
				status, class = "done", "-"
				stored, err := s.Log.Append(sessionID, out)
				if err != nil {
					s.Observe.Finish(turn, "error", "log_append")
					return
				}
				if err := s.appendChatTurn(stored, body, assistantText); err != nil {
					// done 已在 eventlog。仍发给客户端，再标出账本失败，不把错误吞掉。
					class = "ledger_append"
					if writeErr := writeJSON(conn, stored); writeErr != nil {
						s.Observe.Finish(turn, "error", class)
						return
					}
					_ = writeJSON(conn, protocol.Envelope{
						Type:            protocol.TypeError,
						SessionID:       sessionID,
						RunID:           runID,
						ClientRequestID: clientRequestID,
						CharacterID:     s.CharacterID,
						Payload:         eventlog.MustPayload(protocol.ErrorPayload{Error: "estuary ledger append failed"}),
					})
					s.Observe.Finish(turn, "error", class)
					return
				}
				// Only completed, durably recorded turns affect local preferences.
				// This optional projection must not retry or invalidate a chat.
				if body.DraftStory && ctx.Err() == nil {
					// This is a request for a preview. Only the separate, authenticated
					// review endpoint can apply the generated text to the story file.
					_, err := s.Stories.Propose(approval.Proposal{Owner: "local", SessionID: sessionID, RunID: runID, ToolCallID: rand.Text(), Goal: "将本轮剧场回复作为完整新稿", BaseSHA256: base, Text: assistantText})
					if err == nil && ctx.Err() != nil {
						_ = s.Stories.CancelRun("local", sessionID, runID)
						return
					}
					_ = writeJSON(conn, protocol.Envelope{Type: "story_review", SessionID: sessionID, RunID: runID, ClientRequestID: clientRequestID, Payload: eventlog.MustPayload(map[string]bool{"pending": err == nil})})
				}
				if body.Domain != estuary.Scene && ((s.OnSessionChat != nil && s.OnSessionChat(stored.EventID, sessionID, stored.CreatedAt) != nil) || (s.OnChat != nil && s.OnChat(stored.EventID, stored.CreatedAt) != nil)) {
					class = "decision_observe"
				}
				if err := writeJSON(conn, stored); err != nil {
					s.Observe.Finish(turn, status, class)
					return
				}
				s.Observe.Finish(turn, status, class)
				return
			case engine.EventError:
				msg := "turn failed"
				if ev.Err != nil {
					msg = ev.Err.Error()
				}
				out.Payload = eventlog.MustPayload(protocol.ErrorPayload{Error: msg})
				status, class = "error", errClass(ev.Err)
			case engine.EventCancelled:
				out.Type = protocol.TypeCancelled
				status, class = "cancelled", "cancelled"
			case engine.EventApproval:
				out.Type = protocol.TypeError
				out.Payload = eventlog.MustPayload(protocol.ErrorPayload{Error: engine.Unsupported("approval_resolution").Error()})
				status, class = "error", "unsupported"
			}
			if visible > 0 {
				s.Observe.FirstByte(turn, visible)
			}
			stored, err := s.Log.Append(sessionID, out)
			if err != nil {
				s.Observe.Finish(turn, "error", "log_append")
				return
			}
			if err := writeJSON(conn, stored); err != nil {
				s.Observe.Finish(turn, status, class)
				return
			}
			if ev.Type == engine.EventDone || ev.Type == engine.EventError || ev.Type == engine.EventCancelled {
				s.Observe.Finish(turn, status, class)
				return
			}
		}
	}
}

// mergeAssistant 避免把 done 里的全文再拼到已流式缓冲上。
// done 正文已包含缓冲（全文或带此前分片的后缀）时用 done 作为完整助手文本；否则只追加增量。
func mergeAssistant(streamed, done string) string {
	if done == "" {
		return streamed
	}
	if streamed == "" || strings.Contains(done, streamed) {
		return done
	}
	return streamed + done
}

// appendChatTurn 把完成的一轮写进双主体账本。
// 协议重放仍走 eventlog；这里不把账本内容送回模型，也不把 replay_complete / ping 记成对话。
// 角色行在用户行之后失败时，已写入的用户行保留，错误返回给调用方。
func (s *Server) appendChatTurn(stored protocol.Envelope, body protocol.ChatPayload, assistantText string) error {
	if s.Ledger == nil || stored.Type != protocol.TypeDone {
		return nil
	}
	if strings.TrimSpace(assistantText) == "" {
		assistantText = estuary.AssistantText(stored.Payload)
	}
	_, err := estuary.AppendChatTurn(s.Ledger, estuary.ChatTurnInput{
		Envelope:      stored,
		UserMessage:   body.Message,
		Fictional:     body.Domain == estuary.Scene,
		AssistantText: assistantText,
	})
	return err
}

type wsConn struct {
	inner *websocket.Conn
	mu    sync.Mutex
}

func newConn(inner *websocket.Conn) *wsConn { return &wsConn{inner: inner} }

func (c *wsConn) Close() error { return c.inner.Close() }

func writeJSON(conn *wsConn, env protocol.Envelope) error {
	raw, err := env.Bytes()
	if err != nil {
		return err
	}
	conn.mu.Lock()
	defer conn.mu.Unlock()
	_ = conn.inner.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return conn.inner.WriteMessage(websocket.TextMessage, raw)
}

func ListenError(err error) bool {
	return err != nil && !errors.Is(err, http.ErrServerClosed)
}
