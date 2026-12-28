// Package calls owns one local, invitation-gated call. It does not open a
// microphone, dial, invoke the text engine or write transcripts.
package calls

import (
	"context"
	"crypto/rand"
	"net/http"
	"sync"
	"time"

	"github.com/yurika0211/Noema/internal/decisions"
)

const (
	maxSeconds = 300
	maxTurns   = 20
)

type service struct {
	mu          sync.Mutex
	ctx         context.Context
	preferences http.Handler
	call        *session
	now         func() time.Time
}

type session struct {
	id         string
	invitation decisions.Invitation
	seconds    int
	deadline   time.Time
	turn       int
	active     *playback
	reason     string
	done       chan struct{}
}

type playback struct {
	number   int
	speaking bool
	local    bool
	done     chan struct{}
	result   string
}

type view struct {
	State       string                `json:"state"`
	Reason      string                `json:"reason,omitempty"`
	CallID      string                `json:"call_id,omitempty"`
	SessionID   string                `json:"session_id,omitempty"`
	Source      string                `json:"source,omitempty"`
	Invitation  *decisions.Invitation `json:"invitation,omitempty"`
	MaxSeconds  int                   `json:"max_seconds"`
	Seconds     int                   `json:"seconds"`
	RemainingMS int64                 `json:"remaining_ms"`
	MaxTurns    int                   `json:"max_turns"`
	Turn        int                   `json:"turn"`
}

// Open mounts behind Noema's Bearer gate, after stripping /v1/calls.
// preferences must be the same handler used by /v1/decisions.
func Open(ctx context.Context, preferences http.Handler) http.Handler {
	return &service{ctx: ctx, preferences: preferences, now: time.Now}
}

// Mutable state is locked except immutable inputs and closed channels.
// No network writes or playback waits hold the lock.
func (c *session) finish(result string) {
	if p := c.active; p != nil {
		c.active = nil
		p.result = result
		close(p.done)
	}
}

func (c *session) end(reason string) {
	if c.reason != "" {
		return
	}
	c.finish(reason)
	c.reason = reason
	close(c.done)
	// An ended call retains only counters and a coarse stop reason.
	c.id = ""
	c.invitation = decisions.Invitation{}
}

func (s *service) check() {
	c := s.call
	if c == nil || c.reason != "" {
		return
	}
	switch {
	case s.ctx.Err() != nil:
		c.end("shutdown")
	case !decisions.CallAllowed(s.preferences, c.invitation.ID):
		c.end("revoked")
	case !s.now().Before(c.deadline):
		c.end("time_limit")
	case c.active == nil && c.turn >= maxTurns:
		c.end("turn_limit")
	}
}

func (s *service) snapshot() view {
	s.check()
	v := view{State: "idle", MaxSeconds: maxSeconds, MaxTurns: maxTurns}
	c := s.call
	if c == nil || c.reason != "" {
		if c != nil {
			v.State = "ended"
			v.Reason = c.reason
			v.Turn = c.turn
			v.Seconds = c.seconds
		}
		if s.ctx.Err() == nil {
			v.Invitation = decisions.ReadyInvitation(s.preferences)
		}
		return v
	}
	v.State = "listening"
	if p := c.active; p != nil {
		v.State = "recognizing"
		if p.speaking {
			v.State = "speaking"
		}
	}
	v.CallID, v.SessionID, v.Source = c.id, c.invitation.SessionID, c.invitation.Source
	v.Seconds, v.Turn = c.seconds, c.turn
	v.RemainingMS = max(0, c.deadline.Sub(s.now()).Milliseconds())
	return v
}

// The call expires and playback stops even with every client disconnected.
func (s *service) watch(c *session) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-s.ctx.Done():
		case <-tick.C:
		}
		s.mu.Lock()
		s.check()
		ended := c.reason != ""
		s.mu.Unlock()
		if ended {
			return
		}
	}
}

func (s *service) start(id string, seconds int) int {
	if id == "" || seconds < 1 || seconds > maxSeconds {
		return http.StatusBadRequest
	}
	if s.ctx.Err() != nil || (s.call != nil && s.call.reason == "") {
		return http.StatusConflict
	}
	inv, err := decisions.ConsumeInvitation(s.preferences, id)
	if err != nil {
		return http.StatusServiceUnavailable
	}
	if inv == nil {
		return http.StatusConflict
	}
	s.call = &session{id: rand.Text(), invitation: *inv, seconds: seconds,
		deadline: s.now().Add(time.Duration(seconds) * time.Second), done: make(chan struct{})}
	go s.watch(s.call)
	return 0
}

// Stop only a matching, still-current turn. A delayed callback from one device
// must not interrupt a later turn on another.
func (s *service) settle(p *playback, result string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.check()
	if s.call == nil || s.call.active != p {
		return
	}
	switch result {
	case "done", "interrupted":
		s.call.finish(result)
		s.check()
	default:
		s.call.end(result)
	}
}
