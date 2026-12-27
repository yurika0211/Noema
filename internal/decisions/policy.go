// Package decisions applies local consent and contact limits. It never starts
// a model turn, opens a microphone or sends anything outside the local inbox.
package decisions

import (
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // IANA quiet hours also work on hosts without zoneinfo.
)

const (
	day            = 24 * time.Hour
	maxDaily       = 8
	maxEntries     = 64
	inviteLifetime = time.Hour
)

type preferences struct {
	Mode        string `json:"mode"`
	Enabled     bool   `json:"enabled"`
	Invitations bool   `json:"invitations"`
	Suggestions bool   `json:"suggestions"`
	DND         bool   `json:"dnd"`
	QuietFrom   string `json:"quiet_from"`
	QuietTo     string `json:"quiet_to"`
	TimeZone    string `json:"time_zone"`
	DailyLimit  int    `json:"daily_limit"`
}

func (p preferences) validate() error {
	if p.Mode != "friend" && p.Mode != "romantic" && p.Mode != "paused" {
		return errors.New("invalid mode")
	}
	if p.DailyLimit < 0 || p.DailyLimit > maxDaily {
		return fmt.Errorf("daily_limit must be 0..%d", maxDaily)
	}
	if p.TimeZone == "" || p.TimeZone == "Local" || len(p.TimeZone) > 80 || strings.Contains(p.TimeZone, "..") {
		return errors.New("invalid time_zone")
	}
	if _, err := time.LoadLocation(p.TimeZone); err != nil {
		return errors.New("invalid time_zone")
	}
	if p.QuietFrom != "" || p.QuietTo != "" {
		for _, value := range []string{p.QuietFrom, p.QuietTo} {
			t, err := time.Parse("15:04", value)
			if err != nil || t.Format("15:04") != value || p.QuietFrom == p.QuietTo {
				return errors.New("use two distinct HH:MM quiet hours or leave both blank")
			}
		}
	}
	return nil
}

func (p preferences) blocked(now time.Time) string {
	if !p.Enabled {
		return "disabled"
	}
	if p.Mode == "paused" {
		return "paused"
	}
	if p.DND {
		return "dnd"
	}
	if p.QuietFrom != "" {
		loc, err := time.LoadLocation(p.TimeZone)
		if err != nil {
			return "dnd"
		}
		t := now.In(loc).Format("15:04")
		start, end := p.QuietFrom, p.QuietTo
		if (start < end && start <= t && t < end) || (start > end && (t >= start || t < end)) {
			return "dnd"
		}
	}
	return ""
}

// No conversation text or activity content crosses the observation boundary.
type event struct {
	// Only an actual invitation retains the originating session, never the progress log.
	SessionID string    `json:"-"`
	ID        string    `json:"event_id"`
	Kind      string    `json:"kind"`
	At        time.Time `json:"at"`
}

type interest struct {
	Topic  string `json:"topic"`
	Count  int    `json:"count"`
	Source string `json:"source"`
	Stage  string `json:"stage"`
}

type cognition struct {
	Energy      int        `json:"energy"`
	Curiosity   int        `json:"curiosity"`
	Boredom     int        `json:"boredom"`
	SocialDrive int        `json:"social_drive"`
	Focus       int        `json:"focus"`
	Emotion     string     `json:"emotion"`
	Mood        string     `json:"mood"`
	Interests   []interest `json:"interests"`
}

// This is a bounded, replayable heuristic over completed activities. Scores
// explain choices, never determine relationship mode or grant permissions.
func (s *state) profile(now time.Time) cognition {
	c := cognition{Energy: 80, Emotion: "neutral", Mood: "resting", Interests: []interest{}}
	if s.Preferences.blocked(now) != "" {
		c.Energy = 0
	}
	switch idle := now.Sub(s.LastChat.At); {
	case idle < day:
		c.SocialDrive = 80
	case idle < 7*day:
		c.SocialDrive = 40
	}
	for _, topic := range []string{"reading", "story"} {
		var latest, first time.Time
		var firstID string
		item := interest{Topic: topic, Stage: "dormant"}
		for _, e := range s.Progress {
			if e.Kind != topic || now.Sub(e.At) >= 30*day {
				continue
			}
			if e.At.After(latest) {
				latest = e.At
				item.Source = e.ID
			}
			if now.Sub(e.At) < 7*day {
				item.Count++
				if first.IsZero() || e.At.Before(first) {
					first = e.At
					firstID = e.ID
				}
			}
		}
		if latest.IsZero() {
			continue
		}
		if item.Count >= 2 {
			item.Stage = "active"
			item.Source = firstID
		} else if item.Count == 1 {
			item.Stage = "forming"
		}
		c.Interests = append(c.Interests, item)
		c.Curiosity = min(100, c.Curiosity+20*item.Count)
		c.Focus = max(c.Focus, min(100, 30*item.Count))
	}
	c.Boredom = 100 - c.Curiosity
	if c.Focus >= 60 {
		c.Mood = "focused"
	}
	if c.SocialDrive > 40 {
		c.Emotion = "engaged"
	}
	return c
}

type delivery struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
}

type budget struct {
	Used           int       `json:"used"`
	AutomaticUsed  int       `json:"automatic_used"`
	AutomaticLimit int       `json:"automatic_limit"`
	NextInvite     time.Time `json:"next_invite"`
	Blocked        string    `json:"blocked,omitempty"`
}

func (s *state) limits(now time.Time, c cognition) budget {
	b := budget{NextInvite: s.NextInvite, Blocked: s.Preferences.blocked(now)}
	// One rolling window for all deliveries, even across clock/zone or mode
	// changes. Automatic suggestions and invitations also share a soft limit.
	for _, d := range s.Usage {
		if now.Sub(d.At) < day {
			b.Used++
			if d.Kind != "reminder" {
				b.AutomaticUsed++
			}
		}
	}
	b.AutomaticLimit = min(s.Preferences.DailyLimit, c.SocialDrive/40)
	if b.Used >= s.Preferences.DailyLimit && b.Blocked == "" {
		b.Blocked = "daily_limit"
	}
	return b
}

type choice struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
	Topic  string `json:"topic,omitempty"`
	Source string `json:"source,omitempty"`
}

type comparison struct {
	Trigger        event  `json:"trigger"`
	Actual         choice `json:"actual"`
	WithoutHistory choice `json:"without_history"`
}

func (s *state) choose(now time.Time, e event) choice {
	p := s.Preferences
	c := s.profile(now)
	b := s.limits(now, c)
	if b.Blocked != "" {
		return choice{Action: "skip", Reason: b.Blocked}
	}
	if e.Kind == "reminder" {
		return choice{Action: "remind", Reason: "explicit_due_at"}
	}
	if (e.Kind == "chat" && !p.Invitations) || (e.Kind != "chat" && !p.Suggestions) {
		return choice{Action: "skip", Reason: "not_authorized"}
	}
	if now.Sub(e.At) > time.Minute {
		return choice{Action: "skip", Reason: "stale_event"}
	}
	if b.AutomaticUsed >= b.AutomaticLimit {
		return choice{Action: "wait", Reason: "soft_limit"}
	}
	if e.Kind == "chat" {
		if now.Before(b.NextInvite) {
			return choice{Action: "wait", Reason: "cooldown"}
		}
		return choice{Action: "invite", Reason: "completed_chat", Source: e.ID}
	}
	if c.Mood == "focused" {
		for _, item := range c.Interests {
			if item.Topic == e.Kind && item.Stage == "active" {
				for _, d := range s.Usage {
					if d.Kind == item.Topic && now.Sub(d.At) < day {
						return choice{Action: "wait", Reason: "repeat_topic"}
					}
				}
				return choice{Action: "explore", Reason: "repeated_progress", Topic: item.Topic, Source: item.Source}
			}
		}
	}
	return choice{Action: "wait", Reason: "insufficient_progress"}
}
