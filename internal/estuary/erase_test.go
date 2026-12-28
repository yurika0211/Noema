package estuary

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yurika0211/Noema/internal/protocol"
	"github.com/yurika0211/Noema/internal/revocation"
)

func TestEraseCrashBoundaries(t *testing.T) {
	for _, stage := range []string{"published", "rewrite", "index"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			ledger := openTestLedger(t, dir)
			const id = "test_erase"
			const secret = "synthetic-erase"
			_, err := AppendChatTurn(ledger, ChatTurnInput{Envelope: protocol.Envelope{EventID: "shared", SessionID: id}, UserMessage: secret, AssistantText: secret})
			if err != nil {
				t.Fatal(err)
			}
			reserve := func() (bool, error) {
				return revocation.Commit(dir, id, revocation.Entry{Session: id, Scope: "test", Requested: time.Now().UTC()})
			}
			switch stage {
			case "published":
				if ok, err := reserve(); !ok || err != nil {
					t.Fatal(err)
				}
			case "rewrite", "index":
				if stage == "rewrite" {
					ledger.path = filepath.Join(dir, "missing", "events.jsonl")
				} else {
					idx, err := OpenIndex(dir, nil)
					if err != nil {
						t.Fatal(err)
					}
					if err = ledger.AttachIndex(idx); err != nil {
						t.Fatal(err)
					}
					_ = idx.Close()
				}
				if err = ledger.EraseSession(id, reserve); err == nil {
					t.Fatal("false completion")
				}
				if rows, err := ledger.Get("shared"); err != nil || len(rows) > 0 {
					t.Fatalf("stale in-memory rows %v %v", rows, err)
				}
			}
			_ = ledger.Close()
			reopened := openTestLedger(t, dir)
			if rows, err := reopened.Get("shared"); err != nil || len(rows) > 0 {
				t.Fatalf("stale reopened rows %v %v", rows, err)
			}
			raw, err := os.ReadFile(reopened.Path())
			if err != nil || strings.Contains(string(raw), secret) {
				t.Fatal("old payload on disk")
			}
			if _, err := reopened.Append(Record{EventID: "new", SessionID: id, Namespace: NamespaceEvent, SubjectID: SubjectUser}); !errors.Is(err, revocation.ErrRevoked) {
				t.Fatal(err)
			}
		})
	}
}
