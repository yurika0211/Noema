package decisions

import (
	"crypto/rand"
	"slices"
	"time"
)

type reminder struct {
	ID      string    `json:"id"`
	Text    string    `json:"text"`
	DueAt   time.Time `json:"due_at"`
	Skipped string    `json:"skipped,omitempty"`
}

type message struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
	Source    string    `json:"source"`
	Answer    string    `json:"answer,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
}

type state struct {
	Preferences preferences `json:"preferences"`
	SelectedAt  time.Time   `json:"selected_at"`
	Reminders   []reminder  `json:"reminders"`
	Inbox       []message   `json:"inbox"`
	LastChat    event       `json:"last_chat"`
	Progress    []event     `json:"progress"`
	Usage       []delivery  `json:"usage"`
	NextInvite  time.Time   `json:"next_invite"`
	Last        *comparison `json:"last,omitempty"`
}

func initial() state {
	return state{
		Preferences: preferences{Mode: "paused", DailyLimit: 3, TimeZone: "UTC", QuietFrom: "22:00", QuietTo: "08:00"},
		Reminders:   []reminder{}, Inbox: []message{},
	}
}

// Copy the mutable collections before a transaction. A failed write leaves
// the visible state (including budget and consent) untouched.
func (s state) clone() state {
	s.Reminders = slices.Clone(s.Reminders)
	s.Inbox = slices.Clone(s.Inbox)
	s.Progress = slices.Clone(s.Progress)
	s.Usage = slices.Clone(s.Usage)
	return s
}

func (s *state) setPreferences(p preferences, now time.Time) {
	for i, m := range s.Inbox {
		if (m.Answer == "pending" || m.Answer == "accept" || m.Answer == "consumed") &&
			(!p.Invitations || p.Mode != s.Preferences.Mode || p.DailyLimit == 0 || p.blocked(now) != "") {
			s.Inbox[i].Answer = "revoked"
		}
	}
	if !p.Enabled {
		// Re-enabling must never revive a previously authorized plan.
		s.Reminders = []reminder{}
	}
	s.Preferences = p
	s.SelectedAt = now
}

func (s *state) purge(now time.Time) {
	s.Usage = slices.DeleteFunc(s.Usage, func(d delivery) bool { return now.Sub(d.At) >= day })
	s.Progress = slices.DeleteFunc(s.Progress, func(e event) bool { return now.Sub(e.At) >= 30*day })
	if !now.Before(s.NextInvite) {
		s.NextInvite = time.Time{}
	}
}

func (s *state) clear(now time.Time) {
	s.purge(now)
	usage, next := s.Usage, s.NextInvite
	// Keep only rate-limiting timestamps and whether a contact was automatic.
	for i, d := range usage {
		if d.Kind != "reminder" {
			usage[i].Kind = "automatic"
		}
	}
	*s = initial()
	s.Usage, s.NextInvite = usage, next
}

// Generation is pure. No external transport exists in this package.
func generate(mode string, e event, plan choice, text string, now time.Time) message {
	m := message{ID: rand.Text(), Kind: plan.Action, At: now, Source: e.ID}
	switch plan.Action {
	case "remind":
		m.Text = text
		m.ID = e.ID
	case "invite":
		m.Answer = "pending"
		m.SessionID = e.SessionID
		m.Text = "想像朋友一样聊一会儿吗？"
		if mode == "romantic" {
			m.Text = "想和你单独聊一会儿，愿意吗？"
		}
	case "explore":
		m.Text = "要继续上次的阅读吗？"
		if plan.Topic == "story" {
			m.Text = "要继续上次的故事吗？"
		}
	}
	return m
}

// Delivery and budget accounting are committed together, under the same
// lock as revocation. Entries stay local and hold no executable capability.
func (s *state) deliver(m message, e event) {
	if m.Kind == "invite" {
		s.NextInvite = m.At.Add(day)
	}
	if len(s.Inbox) >= maxEntries {
		s.Inbox = s.Inbox[1:]
	}
	s.Inbox = append(s.Inbox, m)
	s.Usage = append(s.Usage, delivery{At: m.At, Kind: e.Kind})
}

func (s *state) observe(e event, now time.Time) bool {
	if !s.Preferences.Enabled || s.Preferences.Mode == "paused" || e.At.Before(s.SelectedAt) || e.At.After(now) {
		return false
	}
	s.purge(now)
	if e.Kind == "chat" {
		if !e.At.After(s.LastChat.At) || e.ID == s.LastChat.ID {
			return false
		}
		s.LastChat = e
	} else {
		for _, old := range s.Progress {
			if old.Kind == e.Kind && old.ID == e.ID {
				return false
			}
		}
		if len(s.Progress) >= maxEntries {
			s.Progress = s.Progress[1:]
		}
		s.Progress = append(s.Progress, e)
	}
	// Keep the trigger, last chat and all permissions/budgets fixed. Only
	// remove earlier activity evidence in the counterfactual run.
	control := *s
	control.Progress = nil
	if e.Kind != "chat" {
		control.Progress = []event{e}
	}
	plan := s.choose(now, e)
	s.Last = &comparison{Trigger: e, Actual: plan, WithoutHistory: control.choose(now, e)}
	if plan.Action == "invite" || plan.Action == "explore" {
		s.deliver(generate(s.Preferences.Mode, e, plan, "", now), e)
	}
	return true
}

func (s *state) processDue(now time.Time) bool {
	changed := false
	for i, m := range s.Inbox {
		if (m.Answer == "pending" || m.Answer == "accept") && now.Sub(m.At) >= inviteLifetime {
			s.Inbox[i].Answer = "expired"
			changed = true
		}
	}
	for i := 0; i < len(s.Reminders); {
		r := s.Reminders[i]
		if r.Skipped != "" || now.Before(r.DueAt) {
			i++
			continue
		}
		changed = true
		e := event{ID: r.ID, At: r.DueAt, Kind: "reminder"}
		plan := s.choose(now, e)
		if now.Sub(r.DueAt) >= day {
			plan = choice{Action: "skip", Reason: "expired"}
		}
		if plan.Action == "skip" {
			s.Reminders[i].Skipped = plan.Reason
			i++
			continue
		}
		s.purge(now)
		s.deliver(generate(s.Preferences.Mode, e, plan, r.Text, now), e)
		s.Reminders = slices.Delete(s.Reminders, i, i+1)
	}
	return changed
}

func (s *state) respond(id, answer string, now time.Time) bool {
	for i, m := range s.Inbox {
		if m.ID != id || m.Answer != "pending" || now.Before(m.At) || now.Sub(m.At) >= inviteLifetime {
			continue
		}
		if answer == "accept" && (!s.Preferences.Invitations || s.Preferences.blocked(now) != "") {
			return false
		}
		s.Inbox[i].Answer = answer
		if answer == "decline" {
			s.NextInvite = now.Add(3 * day)
		}
		return true
	}
	return false
}
