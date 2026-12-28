package lucky

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/paths"
	"github.com/yurika0211/Noema/internal/revocation"
)

// This SDK pin generates decimal UnixNano IDs. Never let an arbitrary URL
// component or another adapter's ID reach the SDK's recursive removal path.
var sdkSessionID = regexp.MustCompile(`^[0-9]{1,19}$`)

func (a *Adapter) CanEraseSession(id string) bool {
	return a != nil && sdkSessionID.MatchString(id)
}

// On the first attempt a missing SDK session may mean another home was
// selected. Only a journaled retry can accept an already absent transcript.
func (a *Adapter) CheckSessionErasure(id string) error {
	if !a.CanEraseSession(id) {
		return engine.Unsupported("session_erasure_scope")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	found, err := a.hasSessionLocked(id)
	if err != nil {
		return err
	}
	if !found {
		return engine.Unsupported("session_erasure_scope")
	}
	return nil
}

func (a *Adapter) hasSessionLocked(id string) (bool, error) {
	if a.agent == nil {
		return false, errors.New("lucky adapter: closed")
	}
	root := filepath.Join(a.home, "sessions")
	if actual, err := paths.Resolve(root); err != nil || actual != root {
		return false, engine.Unsupported("session_erasure_scope")
	}
	items, err := a.agent.ListSessions()
	if err != nil {
		return false, err
	}
	for _, item := range items {
		if item.ID == id {
			return true, nil
		}
	}
	return false, nil
}

// DeleteSession also invalidates the SDK's page cache, forgets volatile
// conversation state and cancels outstanding calls. An interrupted retry can
// legitimately find the session already absent. Check for orphaned storage
// before acknowledging that case, without opening or editing transcripts.
func (a *Adapter) EraseSession(ctx context.Context, id string) error {
	if !a.CanEraseSession(id) {
		return engine.Unsupported("session_erasure_scope")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	found, err := a.hasSessionLocked(id)
	if err != nil {
		return err
	}
	if found {
		if err := a.agent.DeleteSession(id); err != nil {
			return err
		}
	}
	for _, suffix := range []string{"", ".md", ".meta.json"} {
		_, err := os.Lstat(filepath.Join(a.home, "sessions", id+suffix))
		if !errors.Is(err, os.ErrNotExist) {
			return errors.New("lucky adapter: transcript deletion unverified")
		}
	}
	return revocation.SyncDir(filepath.Join(a.home, "sessions"))
}
