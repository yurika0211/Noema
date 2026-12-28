package calls

import (
	"encoding/json"
	"io"
	"net/http"
)

type turnKey struct {
	CallID string `json:"call_id"`
	Turn   int    `json:"turn"`
}

type turnRequest struct {
	turnKey
	Phrase     string `json:"phrase"`
	LocalVoice bool   `json:"local_voice"`
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(new(any)) == io.EOF
}

func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "unexpected query", 400)
		return
	}
	var (
		start struct {
			ID      string `json:"invitation_id"`
			Seconds int    `json:"seconds"`
		}
		call struct {
			CallID string `json:"call_id"`
		}
		key  turnKey
		turn turnRequest
		ack  struct {
			turnKey
			Result string `json:"result"`
		}
		input any
	)
	route := r.Method + " " + r.URL.Path
	switch route {
	case "GET /", "DELETE /":
	case "POST /start":
		input = &start
	case "POST /turn":
		input = &turn
	case "POST /interrupt":
		input = &key
	case "POST /hangup":
		input = &call
	case "POST /playback":
		input = &ack
	default:
		http.NotFound(w, r)
		return
	}
	if input != nil && !decode(w, r, input) {
		http.Error(w, "invalid input", 400)
		return
	}
	s.mu.Lock()
	s.check()
	c := s.call
	var p *playback
	if c != nil {
		p = c.active
	}
	matches := func(id string) bool { return id != "" && c != nil && c.id == id }
	var status int
	switch route {
	case "DELETE /":
		// An ended screen can go stale while a second client connects.
		// Only hangup with the current call ID may end an active call.
		if c != nil && c.reason == "" {
			status = http.StatusConflict
		} else {
			s.call = nil
		}
	case "POST /start":
		status = s.start(start.ID, start.Seconds)
	case "POST /hangup":
		if !matches(call.CallID) {
			status = 409
		} else {
			c.end("hung_up")
		}
	case "POST /interrupt":
		if !matches(key.CallID) || p == nil || key.Turn != p.number {
			status = 409
		} else {
			c.finish("interrupted")
		}
	case "POST /playback":
		switch {
		case ack.Result != "done" && ack.Result != "failed":
			status = 400
		case !matches(ack.CallID) || p == nil || !p.local || !p.speaking || ack.Turn != p.number:
			status = 409
		case ack.Result == "failed":
			c.end("tts_failed")
		default:
			c.finish("done")
		}
	case "POST /turn":
		sample, ok := samples[turn.Phrase]
		switch {
		case !ok:
			status = 400
		case !matches(turn.CallID) || p != nil || turn.Turn != c.turn+1:
			status = 409
		default:
			c.turn++
			p = &playback{number: c.turn, local: turn.LocalVoice, done: make(chan struct{})}
			c.active = p
			s.mu.Unlock()
			s.stream(w, r, p, sample)
			return
		}
	}
	if status != 0 {
		s.mu.Unlock()
		http.Error(w, http.StatusText(status), status)
		return
	}
	v := s.snapshot()
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
