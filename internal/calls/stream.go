package calls

import (
	"encoding/json"
	"net/http"
	"time"
)

// These named samples simulate recognition output. Clients cannot submit
// arbitrary audio or text. No sample ever becomes a real chat turn.
type sample struct{ heard, response string }

var samples = map[string]sample{
	"hello":    {"你好。", "你好，听得到。"},
	"continue": {"我们继续聊吧。", "好，我们可以回到刚才的文字会话。"},
	"unclear":  {},
}

type frame struct {
	Type   string `json:"type"`
	Turn   int    `json:"turn"`
	Text   string `json:"text,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func (s *service) stream(w http.ResponseWriter, r *http.Request, p *playback, sample sample) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Accel-Buffering", "no")
	ctl := http.NewResponseController(w)
	enc := json.NewEncoder(w)
	emit := func(kind, text, reason string) bool {
		if kind == "recognized" || kind == "speech" {
			select {
			case <-p.done:
				return false
			default:
			}
		}
		_ = ctl.SetWriteDeadline(time.Now().Add(2 * time.Second))
		defer ctl.SetWriteDeadline(time.Time{})
		err := enc.Encode(frame{Type: kind, Turn: p.number, Text: text, Reason: reason})
		if err != nil || ctl.Flush() != nil {
			s.settle(p, "disconnected")
			return false
		}
		return true
	}
	wait := func(d time.Duration) bool {
		select {
		case <-p.done:
			return false
		case <-r.Context().Done():
			s.settle(p, "disconnected")
			return false
		case <-time.After(d):
			return true
		}
	}
	if !emit("recognizing", "", "") {
		return
	}
	if wait(150 * time.Millisecond) {
		s.mu.Lock()
		s.check()
		current := s.call != nil && s.call.active == p
		if current && sample.heard != "" {
			p.speaking = true
		}
		s.mu.Unlock()
		if current && sample.heard == "" {
			s.settle(p, "asr_failed")
		} else if current && emit("recognized", sample.heard, "") && emit("speech", sample.response, "") {
			// The browser explicitly acknowledges completion/failure of an
			// opted-in local voice. Caption-only clients use simulated timing.
			if p.local {
				if wait(15 * time.Second) {
					s.settle(p, "tts_failed")
				}
			} else if wait(2 * time.Second) {
				s.settle(p, "done")
			}
		}
	}
	<-p.done
	switch p.result {
	case "done", "interrupted":
		emit(p.result, "", "")
	default:
		emit("ended", "", p.result)
	}
}
