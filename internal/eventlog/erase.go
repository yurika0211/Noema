package eventlog

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/revocation"
)

// AcquireSession protects a CLI turn or interactive loop in a separate process.
func AcquireSession(dir, id string) (func(), error) { return revocation.Acquire(dir, id) }

func (s *Store) checkLocked(id string) error {
	if s.closed {
		return errors.New("eventlog: closed")
	}
	if len(s.revoked) != 0 {
		if _, ok := s.revoked[revocation.Digest(id)]; ok {
			return revocation.ErrRevoked
		}
	}
	return nil
}

// Each socket and each asynchronous forward owns its own lease. Erasure must
// not race a replay snapshot already returned to a writer or a final ledger append.
func (s *Store) AcquireSession(id string) (func(), error) {
	if !revocation.Valid(id) {
		return nil, revocation.ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkLocked(id); err != nil {
		return nil, err
	}
	if s.leases == nil {
		s.leases = map[string]int{}
	}
	s.leases[id]++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.leases[id]--
		if s.leases[id] == 0 {
			delete(s.leases, id)
		}
	}), nil
}

type Review struct {
	LastSeq int64 `json:"last_seq"`
	Size    int64 `json:"-"`
	Pending bool  `json:"pending"`
}

func (s *Store) ReviewSession(id, scope string) (Review, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reviewLocked(id, scope)
}

func (s *Store) reviewLocked(id, scope string) (Review, error) {
	if !revocation.Valid(id) || scope == "" || s.dir == "" || s.closed {
		return Review{}, revocation.ErrInvalid
	}
	if e, ok := s.revoked[revocation.Digest(id)]; ok {
		if e.Completed != nil {
			return Review{}, revocation.ErrRevoked
		}
		if e.Scope != scope {
			return Review{}, engine.Unsupported("session_erasure_scope")
		}
		return Review{Pending: true}, nil
	}
	if s.leases[id] != 0 {
		return Review{}, revocation.ErrBusy
	}
	log, err := s.stateLocked(id)
	if err != nil {
		return Review{}, err
	}
	if log == nil || len(log.events)+len(log.runs) == 0 {
		return Review{}, engine.ErrNotFound
	}
	return Review{LastSeq: log.seq, Size: log.size}, nil
}

// ReserveSession is called under the ledger lock. Once published the intent
// blocks reads, writes and idempotent replays, even if cleanup later fails.
func (s *Store) ReserveSession(id, scope string, want Review) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, err := s.reviewLocked(id, scope)
	if err != nil {
		return false, err
	}
	if got != want {
		return false, revocation.ErrBusy
	}
	if got.Pending {
		return true, nil
	}
	e := revocation.Entry{Session: id, Scope: scope, Requested: time.Now().UTC()}
	ok, err := revocation.Commit(s.dir, id, e)
	if ok {
		s.revoked[revocation.Digest(id)] = e
	}
	return ok, err
}

func (s *Store) PendingSessions(scope string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for _, e := range s.revoked {
		if e.Completed == nil && scope == e.Scope {
			ids = append(ids, e.Session)
		}
	}
	return ids
}

func (s *Store) PurgeSession(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.revoked[revocation.Digest(id)]; e.Session != id || id == "" {
		return errors.New("no pending withdrawal")
	}
	if log := s.sessions[id]; log != nil {
		delete(s.sessions, id)
		if log.file != nil {
			if err := log.file.Close(); err != nil {
				return err
			}
		}
	}
	// A replaced sessions directory must not redirect deletion outside state.
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Lstat("sessions")
	if err != nil || !info.IsDir() {
		return errors.New("invalid protocol directory")
	}
	if err := root.Remove(filepath.Join("sessions", fileName(id))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return revocation.SyncDir(filepath.Join(s.dir, "sessions"))
}

func (s *Store) CompleteSession(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := revocation.Digest(id)
	e := s.revoked[key]
	if e.Session != id || id == "" {
		return errors.New("no pending withdrawal")
	}
	now := time.Now().UTC()
	e.Completed = &now
	e.Session = ""
	e.Scope = ""
	ok, err := revocation.Commit(s.dir, id, e)
	if ok {
		s.revoked[key] = e
	}
	return err
}
