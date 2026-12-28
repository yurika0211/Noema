package decisions

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Mode reads the owner's explicit choice. Disabled or unknown handlers confer
// no context. An enabled, paused relationship remains distinguishable.
func Mode(h http.Handler) string {
	s, ok := h.(*service)
	if !ok || s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.data.Preferences
	if p.Enabled {
		switch p.Mode {
		case "friend", "romantic", "paused":
			return p.Mode
		}
	}
	return ""
}

// ForgetInvitations removes even an accepted or consumed invitation without
// restoring contact budget. A connected simulation rechecks this grant.
func ForgetInvitations(h http.Handler, session string) error {
	s, ok := h.(*service)
	if !ok || s == nil || session == "" {
		return errors.New("invalid session invitation withdrawal")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data.clone()
	next.Inbox = slices.DeleteFunc(next.Inbox, func(m message) bool { return m.Kind == "invite" && m.SessionID == session })
	if len(next.Inbox) == len(s.data.Inbox) {
		return nil
	}
	return s.commit(next)
}

// ObserveSessionChat associates a completed text turn with its invitation.
// Never copy the chat text, credentials or replay cursor into this store.
func ObserveSessionChat(h http.Handler, eventID, sessionID string, at time.Time) error {
	if len(sessionID) > 256 || !utf8.ValidString(sessionID) || strings.TrimSpace(sessionID) == "" {
		return errors.New("decisions: invalid originating session")
	}
	return observe(h, event{ID: eventID, Kind: "chat", At: at.UTC(), SessionID: sessionID})
}

// Invitation is the only information handed to the call controller.
type Invitation struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"`
	SessionID string    `json:"session_id,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Already delivered invitations have spent one unit of the daily allowance.
// A zero limit explicitly revokes consent. Never debit a second delivery.
func (s *service) invitation(id, answer string) (Invitation, int) {
	now := s.now().UTC()
	p := s.data.Preferences
	if p.Invitations && p.DailyLimit > 0 && p.blocked(now) == "" {
		for i, m := range s.data.Inbox {
			if m.Kind != "invite" || m.Answer != answer || (id != "" && id != m.ID) || now.Before(m.At) {
				continue
			}
			expires := m.At.Add(inviteLifetime)
			if answer == "accept" && !now.Before(expires) {
				continue
			}
			return Invitation{m.ID, m.Source, m.SessionID, expires}, i
		}
	}
	return Invitation{}, -1
}

// ReadyInvitation exposes only a currently accepted and unspent invitation.
func ReadyInvitation(h http.Handler) *Invitation {
	s, ok := h.(*service)
	if !ok || s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, i := s.invitation("", "accept")
	if i < 0 {
		return nil
	}
	return &v
}

// ConsumeInvitation atomically rechecks and persists single use, even across
// process restarts. An empty result means no grant. Errors are storage failures.
func ConsumeInvitation(h http.Handler, id string) (*Invitation, error) {
	s, ok := h.(*service)
	if !ok || s == nil || id == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, i := s.invitation(id, "accept")
	if i < 0 {
		return nil, nil
	}
	next := s.data.clone()
	next.Inbox[i].Answer = "consumed"
	if err := s.commit(next); err != nil {
		return nil, err
	}
	return &v, nil
}

// CallAllowed stays false after removal, clear or revocation. The invitation
// deadline controls admission only. Active calls have their own deadline.
func CallAllowed(h http.Handler, id string) bool {
	s, ok := h.(*service)
	if !ok || s == nil || id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, i := s.invitation(id, "consumed")
	return i >= 0
}
