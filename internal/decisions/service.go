package decisions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const maxRetries = 3

type service struct {
	mu       sync.Mutex
	path     string
	data     state
	failures int
	now      func() time.Time
}

// Open returns the handler mounted by the launcher behind its Bearer gate.
// One launcher owns a state directory. Cancelling ctx stops the due worker.
func Open(ctx context.Context, stateDir string) (http.Handler, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, errors.New("decisions: state directory required")
	}
	dir := filepath.Join(stateDir, "decisions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("decisions: invalid directory")
	}
	s := &service{path: filepath.Join(dir, "state.json"), data: initial(), now: time.Now}
	info, err = os.Lstat(s.path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Size() > 2<<20 {
			return nil, errors.New("decisions: invalid state file")
		}
		raw, err := os.ReadFile(s.path)
		if err != nil {
			return nil, err
		}
		var stored state
		if json.Unmarshal(raw, &stored) != nil || stored.Preferences.validate() != nil ||
			len(stored.Usage) > maxDaily || len(stored.Progress) > maxEntries ||
			len(stored.Reminders) > maxEntries || len(stored.Inbox) > maxEntries {
			return nil, errors.New("decisions: invalid state")
		}
		s.data = stored
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	go s.work(ctx)
	return s, nil
}

// Commit the new inbox, reminder queue and counters in one replacement.
// Never publish a partially persisted delivery to readers.
func (s *service) commit(next state) error {
	f, err := os.CreateTemp(filepath.Dir(s.path), ".pending-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(next)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), s.path); err != nil {
		return err
	}
	s.data = next
	s.failures = 0
	return nil
}

func (s *service) work(ctx context.Context) {
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if ctx.Err() == nil {
				s.tick()
			}
		}
	}
}

func (s *service) tick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failures >= maxRetries {
		return
	}
	now := s.now().UTC()
	// Nothing due: no copying, writes, model calls or synthesized events.
	for _, r := range s.data.Reminders {
		if r.Skipped == "" && !now.Before(r.DueAt) {
			s.runDue(now)
			return
		}
	}
	for _, m := range s.data.Inbox {
		if (m.Answer == "pending" || m.Answer == "accept") && now.Sub(m.At) >= inviteLifetime {
			s.runDue(now)
			return
		}
	}
}

func (s *service) runDue(now time.Time) {
	next := s.data.clone()
	next.processDue(now)
	if s.commit(next) != nil {
		s.failures++
	}
}

// ObserveChat accepts a completed chat event, never a replay or transcript.
func ObserveChat(h http.Handler, eventID string, at time.Time) error {
	return observe(h, event{ID: eventID, Kind: "chat", At: at.UTC()})
}

// ObserveActivity accepts committed progress only. It cannot initiate a call.
func ObserveActivity(h http.Handler, eventID string, at time.Time, kind string) error {
	if kind != "reading" && kind != "story" {
		return errors.New("decisions: unknown activity")
	}
	return observe(h, event{ID: eventID, Kind: kind, At: at.UTC()})
}

func observe(h http.Handler, e event) error {
	s, ok := h.(*service)
	if !ok || strings.TrimSpace(e.ID) == "" || len(e.ID) > 256 || e.At.IsZero() {
		return errors.New("decisions: invalid observation")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.data.Preferences.Enabled || s.data.Preferences.Mode == "paused" {
		return nil
	}
	if s.failures >= maxRetries {
		return errors.New("decisions: storage requires attention")
	}
	now := s.now().UTC()
	next := s.data.clone()
	// Explicit plans take priority over simultaneous automatic candidates.
	due := next.processDue(now)
	if !next.observe(e, now) && !due {
		return nil
	}
	return s.commit(next)
}
