// Package approval owns a single local story. It cannot execute SDK tools.
// The host may submit a draft, but only the authenticated review endpoint
// can consume the approval and write the reviewed bytes.
package approval

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	owner      = "local"
	tool       = "story.replace"
	target     = "story.txt"
	lifetime   = 5 * time.Minute
	maxText    = 64 << 10
	maxPending = 8
	maxRecords = 512
)

var (
	ErrInvalid  = errors.New("approval: invalid input")
	ErrConflict = errors.New("approval: stale or consumed proposal")
	ErrLimit    = errors.New("approval: capacity reached")
	identifier  = regexp.MustCompile(`^[A-Za-z0-9_:.~-]{1,128}$`)
)

// Proposal carries host-assigned identifiers. Never take these identifiers
// from model arguments. BaseSHA256 must precede drafting, not be auto-rebased.
type Proposal struct {
	Owner      string
	SessionID  string
	RunID      string
	ToolCallID string
	Goal       string
	Text       string
	BaseSHA256 string
}

// Binding is the entire decision payload. The digest covers immutable draft
// bytes, goal, original version, tool, destination, origin and call identity.
type Binding struct {
	ID         string `json:"id"`
	Owner      string `json:"owner"`
	SessionID  string `json:"session_id"`
	RunID      string `json:"run_id"`
	ToolCallID string `json:"tool_call_id"`
	Digest     string `json:"digest"`
}

type episode struct {
	ID   string `json:"id"`
	Goal string `json:"goal"`
}

type record struct {
	Binding  Binding    `json:"binding"`
	Source   string     `json:"source"`
	Base     string     `json:"base_sha256"`
	SHA      string     `json:"sha256"`
	Size     int        `json:"bytes"`
	Status   string     `json:"status"`
	Created  time.Time  `json:"created_at"`
	Expires  time.Time  `json:"expires_at"`
	Resolved *time.Time `json:"resolved_at,omitempty"`
	Episode  *episode   `json:"shared_episode,omitempty"`
}

type preview struct {
	record
	Goal string `json:"goal"`
	Text string `json:"text"`
}

type view struct {
	Target  string    `json:"target"`
	Story   string    `json:"story"`
	Base    string    `json:"base_sha256"`
	Blocked bool      `json:"blocked"`
	Pending []preview `json:"pending"`
	Audit   []record  `json:"audit"`
}

// One launcher owns a state directory. Only proposal metadata is durable
// before approval. Reopening invalidates every outstanding preview.
type Service struct {
	mu        sync.Mutex
	path      string
	workspace os.FileInfo
	seal      string
	audit     []record
	drafts    map[string]Proposal
	now       func() time.Time
	observe   func(string, time.Time, string)
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func (p Proposal) bind(id, source string) Binding {
	data, _ := json.Marshal([]string{id, source, tool, target, p.Owner, p.SessionID, p.RunID, p.ToolCallID, p.Goal, p.Text, p.BaseSHA256})
	return Binding{id, p.Owner, p.SessionID, p.RunID, p.ToolCallID, digest(string(data))}
}

func validText(s string) bool {
	if !utf8.ValidString(s) || strings.TrimSpace(s) == "" {
		return false
	}
	for _, r := range s {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Bidi_Control, r) {
			return false
		}
	}
	return true
}

func validScope(ownerID, session, run, call string) bool {
	return ownerID == owner && identifier.MatchString(session) && identifier.MatchString(run) && identifier.MatchString(call)
}

// Propose is a host-only submission hook. It neither grants consent nor
// returns the story or other pending requests.
func (s *Service) Propose(p Proposal) (Binding, error) {
	return s.propose(p, "host")
}

func (s *Service) propose(p Proposal, source string) (Binding, error) {
	if !validScope(p.Owner, p.SessionID, p.RunID, p.ToolCallID) ||
		len(p.Text) > maxText || len(p.Goal) > 512 || !validText(p.Goal) || !validText(p.Text) {
		return Binding{}, ErrInvalid
	}
	b := p.bind(rand.Text(), source)
	err := s.access(func(root *os.Root, now time.Time) error {
		if len(s.audit) >= maxRecords || len(s.drafts) >= maxPending {
			return ErrLimit
		}
		for _, r := range s.audit {
			k := r.Binding
			if k.Owner == b.Owner && k.SessionID == b.SessionID && k.RunID == b.RunID && k.ToolCallID == b.ToolCallID {
				return ErrConflict
			}
		}
		_, base, err := s.story(root)
		if err != nil {
			return err
		}
		if p.BaseSHA256 != base || digest(p.Text) == base {
			return ErrConflict
		}
		next := append(slices.Clone(s.audit), record{
			Binding: b, Source: source, Base: base, SHA: digest(p.Text), Size: len(p.Text),
			Status: "pending", Created: now, Expires: now.Add(lifetime),
		})
		if err := s.persist(root, next); err != nil {
			return err
		}
		s.drafts[b.ID] = p
		return nil
	})
	if err != nil {
		return Binding{}, err
	}
	return b, nil
}

func (s *Service) BaseSHA256() (string, error) {
	var base string
	err := s.access(func(root *os.Root, _ time.Time) error {
		var err error
		_, base, err = s.story(root)
		return err
	})
	return base, err
}

func (s *Service) snapshot() (view, error) {
	var v view
	err := s.access(func(root *os.Root, _ time.Time) error {
		story, base, err := s.story(root)
		if err != nil && !errors.Is(err, ErrConflict) {
			return err
		}
		v = view{Target: "approval/" + target, Story: story, Base: base, Blocked: err != nil, Pending: []preview{}, Audit: s.audit}
		for _, r := range s.audit {
			if r.Status == "pending" {
				p := s.drafts[r.Binding.ID]
				v.Pending = append(v.Pending, preview{r, p.Goal, p.Text})
			}
		}
		return nil
	})
	return v, err
}

// CancelRun revokes all outstanding previews of this run. The host must
// stop accepting new calls from the run before cancellation.
func (s *Service) CancelRun(ownerID, session, run string) error {
	if !validScope(ownerID, session, run, "cancel") {
		return ErrInvalid
	}
	return s.cancel(ownerID, session, run)
}

// CancelSession invalidates pending previews when their source session is withdrawn.
// Already approved stories and the audit history are separate user-owned records.
func (s *Service) CancelSession(session string) error {
	if !validScope(owner, session, "withdraw", "cancel") {
		return ErrInvalid
	}
	return s.cancel(owner, session, "")
}
func (s *Service) cancel(ownerID, session, run string) error {
	return s.access(func(root *os.Root, now time.Time) error {
		next := slices.Clone(s.audit)
		changed := false
		for i, r := range next {
			k := r.Binding
			if r.Status == "pending" && k.Owner == ownerID && k.SessionID == session && (run == "" || k.RunID == run) {
				next[i].Status, next[i].Resolved = "cancelled", &now
				changed = true
			}
		}
		if !changed {
			return nil
		}
		return s.persist(root, next)
	})
}

func (s *Service) decide(action string, b Binding) error {
	var observed *record
	err := s.access(func(root *os.Root, now time.Time) error {
		i := slices.IndexFunc(s.audit, func(r record) bool { return r.Status == "pending" && r.Binding == b })
		if i < 0 {
			return ErrConflict
		}
		p := s.drafts[b.ID]
		next := slices.Clone(s.audit)
		r := &next[i]
		if p.bind(b.ID, r.Source) != b {
			return ErrConflict
		}
		r.Resolved = &now
		switch action {
		case "cancel", "reject":
			if action == "cancel" {
				r.Status = "cancelled"
			} else {
				r.Status = "rejected"
			}
			return s.persist(root, next)
		case "approve":
		default:
			return ErrInvalid
		}
		// Consume before changing the story. An interrupted or unconfirmed
		// write is never retried, never an episode and never a fresh grant.
		r.Status = "writing"
		if err := s.persist(root, next); err != nil {
			return err
		}
		next = slices.Clone(next)
		r = &next[i]
		r.Status = "failed"
		writeErr := s.writeStory(root, p, r.Expires)
		if writeErr == nil {
			r.Status = "saved"
			r.Episode = &episode{ID: "story_" + b.ID, Goal: p.Goal}
			for j, other := range next {
				if other.Status == "pending" {
					next[j].Status, next[j].Resolved = "superseded", &now
				}
			}
		}
		if err := s.persist(root, next); err != nil {
			return err
		}
		if writeErr != nil {
			return writeErr
		}
		observed = r
		return nil
	})
	if err == nil && observed != nil && s.observe != nil {
		s.observe(observed.Episode.ID, *observed.Resolved, "story")
	}
	return err
}
