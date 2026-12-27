package approval

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	auditFile  = "audit.json"
	maxArchive = 4 << 20
)

var errStorage = errors.New("approval: unsafe or inconsistent workspace")

func Open(stateDir string) (*Service, error) {
	return OpenWithObserver(stateDir, nil)
}

// OpenWithObserver reports a story event only after readback and commitment.
// No draft, goal, path or user-supplied identifier reaches this callback.
func OpenWithObserver(stateDir string, observe func(string, time.Time, string)) (*Service, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, ErrInvalid
	}
	path := filepath.Join(stateDir, "approval")
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return nil, errStorage
	}
	s := &Service{path: path, workspace: info, audit: []record{}, drafts: make(map[string]Proposal), now: time.Now, observe: observe}
	root, err := s.root()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	data, err := read(root, auditFile, maxArchive)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(data, &s.audit) != nil || len(s.audit) == 0 || len(s.audit) > maxRecords {
		return nil, errStorage
	}
	s.seal = digest(string(data))
	seen := make(map[string]bool)
	for _, r := range s.audit {
		b := r.Binding
		if !validScope(b.Owner, b.SessionID, b.RunID, b.ToolCallID) || b.ID == "" || seen[b.ID] ||
			len(b.Digest) != 64 || len(r.Base) != 64 || len(r.SHA) != 64 || r.Size < 1 || r.Size > maxText ||
			(r.Source != "host" && r.Source != "manual") || r.Created.IsZero() || !r.Created.Add(lifetime).Equal(r.Expires) ||
			(r.Status == "pending") != (r.Resolved == nil) || (r.Status == "saved") != (r.Episode != nil) {
			return nil, errStorage
		}
		seen[b.ID] = true
		switch r.Status {
		case "pending", "writing", "unknown", "saved", "failed", "rejected", "cancelled", "expired", "superseded":
		default:
			return nil, errStorage
		}
	}
	if err := s.sweep(root, s.now().UTC()); err != nil {
		return nil, err
	}
	return s, nil
}

// Pin the workspace identity even if the directory gets replaced at runtime.
// All file names are service constants or private random temp names.
func (s *Service) root() (*os.Root, error) {
	info, err := os.Lstat(s.path)
	if err != nil || !info.IsDir() || !os.SameFile(info, s.workspace) {
		return nil, errStorage
	}
	root, err := os.OpenRoot(s.path)
	if err != nil {
		return nil, err
	}
	info, err = root.Stat(".")
	if err != nil || !os.SameFile(info, s.workspace) {
		root.Close()
		return nil, errStorage
	}
	return root, nil
}

func (s *Service) access(fn func(*os.Root, time.Time) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.root()
	if err != nil {
		return err
	}
	defer root.Close()
	now := s.now().UTC()
	if err := s.sweep(root, now); err != nil {
		return err
	}
	return fn(root, now)
}

func (s *Service) sweep(root *os.Root, now time.Time) error {
	var next []record
	for i, r := range s.audit {
		status := ""
		if r.Status == "writing" {
			status = "unknown"
		}
		if r.Status == "pending" {
			if _, ok := s.drafts[r.Binding.ID]; !ok {
				status = "cancelled"
			} else if !now.Before(r.Expires) || now.Before(r.Created) {
				status = "expired"
			}
		}
		if status != "" {
			if next == nil {
				next = slices.Clone(s.audit)
			}
			next[i].Status, next[i].Resolved = status, &now
		}
	}
	if next == nil {
		return nil
	}
	return s.persist(root, next)
}

// Snapshots are immutable after publication. Reject unexpected audit changes
// before replacing the journal. This is a single-writer store, not a lock.
func (s *Service) persist(root *os.Root, next []record) error {
	data, err := json.Marshal(next)
	if err != nil || len(data) > maxArchive {
		return errStorage
	}
	err = replace(root, auditFile, data, s.seal == "", func() error {
		if s.seal == "" {
			return nil
		}
		existing, err := read(root, auditFile, maxArchive)
		if err != nil || digest(string(existing)) != s.seal {
			return errStorage
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.audit = next
	s.seal = digest(string(data))
	for _, r := range next {
		if r.Status != "pending" {
			delete(s.drafts, r.Binding.ID)
		}
	}
	return nil
}

func (s *Service) story(root *os.Root) (string, string, error) {
	for i := len(s.audit) - 1; i >= 0; i-- {
		r := s.audit[i]
		if r.Status != "saved" {
			continue
		}
		data, err := read(root, target, maxText)
		if err != nil || digest(string(data)) != r.SHA {
			return "", "", ErrConflict
		}
		return string(data), r.SHA, nil
	}
	// Never import or overwrite an unrelated pre-existing file.
	if _, err := root.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return "", "", ErrConflict
	}
	return "", digest(""), nil
}

func (s *Service) writeStory(root *os.Root, p Proposal, expires time.Time) error {
	err := replace(root, target, []byte(p.Text), p.BaseSHA256 == digest(""), func() error {
		_, base, err := s.story(root)
		if err != nil || base != p.BaseSHA256 || !s.now().UTC().Before(expires) {
			return ErrConflict
		}
		return nil
	})
	if err != nil {
		return err
	}
	data, err := read(root, target, maxText)
	if err != nil || string(data) != p.Text {
		return errStorage
	}
	return nil
}

func read(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errStorage
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return nil, errStorage
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errStorage
	}
	return data, nil
}

func replace(root *os.Root, name string, data []byte, create bool, check func() error) error {
	tmp := ".new-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(data)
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
	if err := check(); err != nil {
		return err
	}
	if create {
		return root.Link(tmp, name)
	}
	return root.Rename(tmp, name)
}
