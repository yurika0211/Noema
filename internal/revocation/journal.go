// Package revocation persists consent withdrawals independently of the data
// being erased. A pending entry is already a permanent ban on session reuse.
package revocation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var (
	ErrBusy    = errors.New("session in use")
	ErrRevoked = errors.New("session revoked")
	ErrInvalid = errors.New("invalid session id")
	valid      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

func Valid(id string) bool { return valid.MatchString(id) && filepath.IsLocal(id) }

type Entry struct {
	Session   string     `json:"pending_session,omitempty"`
	Scope     string     `json:"scope,omitempty"`
	Requested time.Time  `json:"requested_at"`
	Completed *time.Time `json:"completed_at,omitempty"`
}

func Digest(value string) string {
	d := sha256.Sum256([]byte(value))
	return hex.EncodeToString(d[:])
}

func marker(dir, id string) string {
	return filepath.Join(dir, "revocations", Digest(id)+".json")
}

// Read rejects damaged markers. Never downgrade a pending revocation to a live ID.
func Read(dir string) (map[string]Entry, error) {
	entries := make(map[string]Entry)
	root := filepath.Join(dir, "revocations")
	if err := checkRoot(root); err != nil {
		return nil, err
	}
	files, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".pending-") {
			continue
		}
		if !f.Type().IsRegular() {
			return nil, errors.New("invalid revocation file")
		}
		hash, ok := strings.CutSuffix(f.Name(), ".json")
		raw, err := os.ReadFile(filepath.Join(root, f.Name()))
		if err != nil {
			return nil, err
		}
		var e Entry
		d, err := hex.DecodeString(hash)
		if !ok || err != nil || len(d) != 32 || hash != strings.ToLower(hash) || json.Unmarshal(raw, &e) != nil || e.Requested.IsZero() ||
			(e.Completed == nil && (!Valid(e.Session) || Digest(e.Session) != hash || e.Scope == "")) ||
			(e.Completed != nil && (e.Session != "" || e.Scope != "" || e.Completed.IsZero())) {
			return nil, errors.New("invalid revocation journal")
		}
		entries[hash] = e
	}
	return entries, nil
}

func checkRoot(root string) error {
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return errors.New("invalid revocation directory")
	}
	return nil
}

// Commit publishes the entry before any deletion. The bool distinguishes a
// directory sync failure after rename, which must also block further access.
func Commit(dir, id string, e Entry) (bool, error) {
	path := marker(dir, id)
	root := filepath.Dir(path)
	if err := os.MkdirAll(root, 0700); err != nil {
		return false, err
	}
	if err := checkRoot(root); err != nil {
		return false, err
	}
	if err := SyncDir(dir); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(root, ".pending-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(e)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	return true, SyncDir(root)
}

func SyncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// CLI processes do not share the server's in-memory leases. The CLI holds a
// shared lock while chatting and the eraser takes the exclusive lock before
// checking state. File locks are released automatically on process exit.
func Lock(dir string, exclusive bool) (func(), error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("missing state dir")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".session.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockFile(f, exclusive); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

func Acquire(dir, id string) (func(), error) {
	if !Valid(id) {
		return nil, ErrInvalid
	}
	release, err := Lock(dir, false)
	if err != nil {
		return nil, err
	}
	if err := checkRoot(filepath.Join(dir, "revocations")); err != nil {
		release()
		return nil, err
	}
	_, err = os.Lstat(marker(dir, id))
	if errors.Is(err, os.ErrNotExist) {
		return release, nil
	}
	release()
	if err == nil {
		err = ErrRevoked
	}
	return nil, err
}
