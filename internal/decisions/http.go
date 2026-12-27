package decisions

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type view struct {
	Preferences    preferences `json:"preferences"`
	SelectedAt     time.Time   `json:"selected_at"`
	Inbox          []message   `json:"inbox"`
	Reminders      []reminder  `json:"reminders"`
	Budget         budget      `json:"budget"`
	Cognition      cognition   `json:"cognition"`
	Last           *comparison `json:"last,omitempty"`
	NeedsAttention bool        `json:"needs_attention"`
}

func (s *service) snapshot(now time.Time) view {
	d := &s.data
	profile := d.profile(now)
	return view{
		Preferences: d.Preferences, SelectedAt: d.SelectedAt, Inbox: d.Inbox, Reminders: d.Reminders,
		Budget: d.limits(now, profile), Cognition: profile, Last: d.Last, NeedsAttention: s.failures >= maxRetries,
	}
}

// Decode bounded input before taking the worker lock.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil && dec.Decode(new(any)) == io.EOF
}

type change func(*state, time.Time) int

func parse(w http.ResponseWriter, r *http.Request) (change, int) {
	switch r.Method + " " + r.URL.Path {
	case "GET /":
		return nil, 0
	case "DELETE /":
		return func(d *state, now time.Time) int { d.clear(now); return 0 }, 0
	case "PUT /preferences":
		var p preferences
		if !decode(w, r, &p) || p.validate() != nil {
			return nil, 400
		}
		return func(d *state, now time.Time) int { d.setPreferences(p, now); return 0 }, 0
	case "POST /reminders":
		var input struct {
			Text  string    `json:"text"`
			DueAt time.Time `json:"due_at"`
		}
		if !decode(w, r, &input) {
			return nil, 400
		}
		text := strings.TrimSpace(input.Text)
		if text == "" || utf8.RuneCountInString(text) > 240 || input.DueAt.IsZero() {
			return nil, 400
		}
		return func(d *state, now time.Time) int {
			if !input.DueAt.After(now) {
				return 400
			}
			if !d.Preferences.Enabled || d.Preferences.Mode == "paused" || len(d.Reminders) >= maxEntries {
				return 409
			}
			d.Reminders = append(d.Reminders, reminder{ID: rand.Text(), DueAt: input.DueAt.UTC(), Text: text})
			slices.SortStableFunc(d.Reminders, func(a, b reminder) int { return a.DueAt.Compare(b.DueAt) })
			return 0
		}, 0
	case "POST /cancel":
		var input struct {
			ID string `json:"id"`
		}
		if !decode(w, r, &input) || input.ID == "" {
			return nil, 400
		}
		return func(d *state, _ time.Time) int {
			count := len(d.Reminders) + len(d.Inbox)
			d.Reminders = slices.DeleteFunc(d.Reminders, func(r reminder) bool { return r.ID == input.ID })
			d.Inbox = slices.DeleteFunc(d.Inbox, func(m message) bool { return m.ID == input.ID })
			if count == len(d.Reminders)+len(d.Inbox) {
				return 404
			}
			return 0
		}, 0
	case "POST /respond":
		var input struct {
			ID     string `json:"id"`
			Answer string `json:"answer"`
		}
		if !decode(w, r, &input) || input.ID == "" || (input.Answer != "accept" && input.Answer != "decline") {
			return nil, 400
		}
		return func(d *state, now time.Time) int {
			if !d.respond(input.ID, input.Answer, now) {
				return 409
			}
			return 0
		}, 0
	case "POST /retry":
		return func(d *state, now time.Time) int { d.processDue(now); return 0 }, 0
	default:
		return nil, 404
	}
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" {
		http.Error(w, "unexpected query", 400)
		return
	}
	update, status := parse(w, r)
	if status != 0 {
		http.Error(w, http.StatusText(status), status)
		return
	}
	s.mu.Lock()
	now := s.now().UTC()
	if update != nil {
		next := s.data.clone()
		next.purge(now)
		if status = update(&next, now); status == 0 && s.commit(next) != nil {
			status = http.StatusServiceUnavailable
		}
	}
	// State snapshots are immutable. Slow clients cannot stall the worker.
	result := s.snapshot(now)
	s.mu.Unlock()
	if status != 0 {
		http.Error(w, http.StatusText(status), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
