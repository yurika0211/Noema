package estuary

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func attachTestIndex(t *testing.T, l *Ledger) *Index {
	t.Helper()
	idx, err := OpenIndex(l.Dir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := idx.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := l.AttachIndex(idx); err != nil {
		t.Fatal(err)
	}
	return idx
}

func mustHit(t *testing.T, l *Ledger, subject, q string, want ...string) {
	t.Helper()
	rows, err := l.Search(context.Background(), subject, q)
	if err != nil || len(rows) != len(want) {
		t.Fatalf("search[%s] %q = %+v %v, want %v", subject, q, rows, err, want)
	}
	for i, r := range rows {
		if r.SubjectID != subject || r.Content != want[i] {
			t.Fatalf("incorrect index hit: %+v", r)
		}
	}
}

func TestIndexSourceCheckRebuildAndSecureDeletion(t *testing.T) {
	dir := t.TempDir()
	l := openTestLedger(t, dir)
	chat(t, l, "shared", "私密事件甲", "私密事件乙")
	idx := attachTestIndex(t, l)
	mustHit(t, l, SubjectUser, "私密", "私密事件甲")
	mustHit(t, l, SubjectCharacter, "私密", "私密事件乙")
	mustHit(t, l, SubjectUser, "根本不存在的查询")
	if _, err := l.Search(context.Background(), "../user", "私密"); !errors.Is(err, errInvalid) {
		t.Fatalf("untrusted subject: %v", err)
	}
	if _, err := idx.subject("other"); !errors.Is(err, errInvalid) {
		t.Fatalf("untrusted db: %v", err)
	}

	user, err := idx.subject(SubjectUser)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟意外遗留的数据，包括有效 ID 上的另一个主体的正文。
	if _, err := user.db.Exec("UPDATE texts SET content='私密事件乙'; INSERT INTO texts VALUES ('gone','过时记录','[]')"); err != nil {
		t.Fatal(err)
	}
	mustHit(t, l, SubjectUser, "私密")
	mustHit(t, l, SubjectUser, "过时记录")
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = openTestLedger(t, dir)
	idx = attachTestIndex(t, l)
	mustHit(t, l, SubjectUser, "私密", "私密事件甲")
	user, err = idx.subject(SubjectUser)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := user.db.QueryRow("SELECT count(*) FROM texts").Scan(&n); err != nil || n != 1 {
		t.Fatalf("orphan rows: %d %v", n, err)
	}

	fix := command("shared", "correct")
	fix.Text = "纠正记录"
	if _, err := l.Revise(fix); err != nil {
		t.Fatal(err)
	}
	mustHit(t, l, SubjectUser, "私密")
	mustHit(t, l, SubjectUser, "纠正", "纠正记录")
	mustHit(t, l, SubjectCharacter, "私密", "私密事件乙")
	d := command("shared", "delete")
	d.Revision = 2
	if _, err := l.Revise(d); err != nil {
		t.Fatal(err)
	}
	mustHit(t, l, SubjectUser, "纠正")
	mustHit(t, l, SubjectCharacter, "私密")
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{SubjectUser, SubjectCharacter} {
		b, err := os.ReadFile(filepath.Join(dir, "estuary", "index", subject+".sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		for _, phrase := range []string{"私密事件", "纠正记录", "过时记录"} {
			if strings.Contains(string(b), phrase) {
				t.Fatalf("retained plaintext %q in %s", phrase, subject)
			}
		}
	}
	l = openTestLedger(t, dir)
	attachTestIndex(t, l)
	mustHit(t, l, SubjectUser, "纠正")
	mustHit(t, l, SubjectCharacter, "私密")
}

func TestIndexExpiryAndRollback(t *testing.T) {
	l := openTestLedger(t, t.TempDir())
	idx := attachTestIndex(t, l)
	chat(t, l, "expired", "过期测试", "")
	orig := l.path
	l.path = filepath.Join(l.dir, "missing", "events.jsonl")
	if _, err := l.Revise(command("expired", "expire")); err == nil {
		t.Fatal("expected write failure")
	}
	l.path = orig
	mustHit(t, l, SubjectUser, "过期", "过期测试")
	if _, err := l.Revise(command("expired", "expire")); err != nil {
		t.Fatal(err)
	}
	mustHit(t, l, SubjectUser, "过期")
	now := time.Now()
	past := now.Add(-time.Hour)
	future := now.Add(time.Hour)
	for _, id := range []string{"expired-on-arrival", "deadline", "pending", "unknown", "scene", "inference", "draft"} {
		r := Record{SubjectID: SubjectUser, Namespace: NamespaceEvent, EventID: id, CreatedAt: now.Add(-2 * time.Hour), Payload: map[string]any{"text": "样例" + id}, Provenance: &Provenance{Source: SourceUser}}
		switch id {
		case "expired-on-arrival":
			r.ValidUntil = &past
		case "deadline":
			r.ValidUntil = &future
		case "pending":
			r.ValidFrom = future
		case "unknown":
			r.Provenance = nil
		case "scene":
			r.Provenance.Domain = Scene
		case "inference":
			r.Provenance.Claim = Inference
		case "draft":
			r.Status = Draft
		}
		if _, err := l.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	mustHit(t, l, SubjectUser, "样例", "样例deadline")
	if !l.nextTransition.Equal(future) {
		t.Fatalf("missing deadline %v", l.nextTransition)
	}
	// 推进测试数据的时间边界，避免依赖 sleep。
	l.records[l.positions[recordKey{SubjectUser, "deadline"}]].ValidUntil = &past
	l.records[l.positions[recordKey{SubjectUser, "pending"}]].ValidFrom = past
	l.nextTransition = past
	mustHit(t, l, SubjectUser, "样例", "样例pending")
	store, err := idx.subject(SubjectUser)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := store.db.QueryRow("SELECT event_id FROM texts").Scan(&id); err != nil || id != "pending" {
		t.Fatalf("expiry transition: %s %v", id, err)
	}
}

func TestConcurrentIndexReadAndRevision(t *testing.T) {
	l := openTestLedger(t, t.TempDir())
	attachTestIndex(t, l)
	chat(t, l, "evt", "口味 A", "口味 B")
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				rows, err := l.Search(context.Background(), SubjectUser, "口味")
				if err != nil || len(rows) != 1 || (rows[0].Content != "口味 A" && rows[0].Content != "口味 C") {
					t.Errorf("uncommitted hit: %v %v", rows, err)
					return
				}
			}
		}()
	}
	fix := command("evt", "correct")
	fix.Text = "口味 C"
	if _, err := l.Revise(fix); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	mustHit(t, l, SubjectUser, "口味", "口味 C")
}
