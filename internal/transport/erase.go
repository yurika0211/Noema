package transport

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"sync"
	"time"

	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/eventlog"
	"github.com/yurika0211/Noema/internal/revocation"
)

type sessionEraser interface {
	CanEraseSession(string) bool
	EraseSession(context.Context, string) error
}

type challenge struct {
	id      string
	expires time.Time
	review  eventlog.Review
}

type erasure struct {
	server     *Server
	engine     sessionEraser
	scope      string
	mu         sync.Mutex
	challenges map[string]challenge
}

func (s *Server) registerErasure(mux *http.ServeMux) {
	engine, ok := s.Engine.(sessionEraser)
	if !ok || s.Log == nil || s.Log.Dir() == "" || s.Log.Dir() != s.Ledger.Dir() {
		return
	}
	home := ""
	if adapter, ok := s.Engine.(interface{ HomeDir() string }); ok {
		home = adapter.HomeDir()
	}
	e := &erasure{server: s, engine: engine, scope: revocation.Digest(fmt.Sprintf("%T:%s", s.Engine, home)), challenges: make(map[string]challenge)}
	// Only resume previously confirmed withdrawals for this engine and home.
	// Pending sessions stay blocked even when a dependency is still down.
	for _, id := range s.Log.PendingSessions(e.scope) {
		if !engine.CanEraseSession(id) || e.erase(context.Background(), id, eventlog.Review{Pending: true}) != nil {
			log.Print("noema: pending session withdrawal requires retry")
		}
	}
	mux.HandleFunc("POST /v1/inspector/erase/preview", e.request)
	mux.HandleFunc("POST /v1/inspector/erase/confirm", e.request)
}

type eraseRequest struct {
	Session string `json:"session_id"`
	Token   string `json:"token,omitempty"`
	Confirm string `json:"confirm,omitempty"`
}

func (e *erasure) request(w http.ResponseWriter, r *http.Request) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		http.Error(w, "application/json required", http.StatusUnsupportedMediaType)
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	var q eraseRequest
	if r.URL.RawQuery != "" || dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF || !revocation.Valid(q.Session) {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if !e.engine.CanEraseSession(q.Session) {
		http.Error(w, "unsupported session", http.StatusUnprocessableEntity)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/inspector/erase/preview" {
		if q.Token != "" || q.Confirm != "" {
			http.Error(w, "invalid preview", http.StatusBadRequest)
			return
		}
		review, err := e.server.Log.ReviewSession(q.Session, e.scope)
		if err != nil {
			eraseError(w, err)
			return
		}
		if err := e.checkScope(q.Session, review); err != nil {
			eraseError(w, err)
			return
		}
		token := rand.Text()
		now := time.Now()
		e.mu.Lock()
		for key, c := range e.challenges {
			if !now.Before(c.expires) || c.id == q.Session {
				delete(e.challenges, key)
			}
		}
		if len(e.challenges) >= 64 {
			e.mu.Unlock()
			http.Error(w, "too many previews", http.StatusTooManyRequests)
			return
		}
		e.challenges[token] = challenge{q.Session, now.Add(2 * time.Minute), review}
		e.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "last_seq": review.LastSeq, "pending": review.Pending})
		return
	}
	e.mu.Lock()
	c, ok := e.challenges[q.Token]
	delete(e.challenges, q.Token)
	e.mu.Unlock()
	if !ok || c.id != q.Session || q.Confirm != q.Session || !time.Now().Before(c.expires) {
		http.Error(w, "preview required", http.StatusConflict)
		return
	}
	if err := e.erase(r.Context(), q.Session, c.review); err != nil {
		eraseError(w, err)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "erased"})
}

func eraseError(w http.ResponseWriter, err error) {
	code := http.StatusServiceUnavailable
	switch {
	case errors.Is(err, revocation.ErrInvalid):
		code = http.StatusBadRequest
	case errors.Is(err, engine.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, revocation.ErrBusy):
		code = http.StatusConflict
	case errors.Is(err, revocation.ErrRevoked):
		code = http.StatusGone
	case errors.Is(err, engine.ErrUnsupported):
		code = http.StatusUnprocessableEntity
	}
	http.Error(w, http.StatusText(code), code)
}

func (e *erasure) checkScope(id string, review eventlog.Review) error {
	if adapter, ok := e.engine.(interface{ CheckSessionErasure(string) error }); ok && !review.Pending {
		return adapter.CheckSessionErasure(id)
	}
	return nil
}

func (e *erasure) erase(ctx context.Context, id string, review eventlog.Review) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s := e.server
	release, err := revocation.Lock(s.Log.Dir(), true)
	if err != nil {
		return err
	}
	defer release()
	if err = e.checkScope(id, review); err != nil {
		return err
	}
	err = s.Ledger.EraseSession(id, func() (bool, error) { return s.Log.ReserveSession(id, e.scope, review) })
	if err != nil {
		return err
	}
	if s.OnErase != nil {
		if err := s.OnErase(id); err != nil {
			return err
		}
	}
	if err := s.Log.PurgeSession(id); err != nil {
		return err
	}
	if err := e.engine.EraseSession(ctx, id); err != nil {
		return errors.New("engine deletion pending")
	}
	return s.Log.CompleteSession(id)
}
