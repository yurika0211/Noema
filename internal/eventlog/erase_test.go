package eventlog

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yurika0211/Noema/internal/protocol"
	"github.com/yurika0211/Noema/internal/revocation"
)

func TestEraseRejectsAliasAndDamagedJournal(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id := "legacy/name"
	if _, err := store.Append(id, protocol.Envelope{Type: protocol.TypeDone}); err != nil {
		t.Fatal(err)
	}
	alias := strings.TrimSuffix(fileName(id), ".jsonl")
	if _, err := store.ReviewSession(alias, "scope"); !errors.Is(err, revocation.ErrInvalid) {
		t.Fatal(err)
	}
	if _, _, err := store.Snapshot(alias, 0); !errors.Is(err, revocation.ErrInvalid) {
		t.Fatal(err)
	}
	if len(store.After(id, 0)) != 1 {
		t.Fatal("alias changed original")
	}
	root := filepath.Join(dir, "revocations")
	if err = os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(root, revocation.Digest("id")+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Open(dir); err == nil {
		t.Fatal("malformed journal reopened")
	}
}

func TestEraseRejectsRedirectedDirectories(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const id = "synthetic"
	if _, err := store.Append(id, protocol.Envelope{Type: protocol.TypeDone}); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, "revocations")); err != nil {
		t.Skip("directory links unavailable")
	}
	review, err := store.ReviewSession(id, "scope")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.ReserveSession(id, "scope", review); ok || err == nil {
		t.Fatal("published through directory link")
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("opened a redirected journal")
	}
	if err := os.Remove(filepath.Join(dir, "revocations")); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.ReserveSession(id, "scope", review); !ok || err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "sessions")
	if err := os.Rename(root, root+"-original"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, root); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(other, fileName(id))
	if err := os.WriteFile(keep, []byte("backup"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.PurgeSession(id); err == nil {
		t.Fatal("purged via directory link")
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "backup" {
		t.Fatal("changed another directory")
	}
}
