package estuary

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yurika0211/Noema/internal/protocol"
)

func openTestLedger(t testing.TB, dir string) *Ledger {
	t.Helper()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := l.Close(); err != nil {
			t.Error(err)
		}
	})
	return l
}

func chat(t testing.TB, l *Ledger, id, user, assistant string) {
	t.Helper()
	_, err := AppendChatTurn(l, ChatTurnInput{
		Envelope:    protocol.Envelope{EventID: id, SessionID: "s-" + id, CreatedAt: time.Now().Add(-24 * time.Hour)},
		UserMessage: user, AssistantText: assistant,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mustRecall(t testing.TB, l *Ledger, subject, ns, q string, want ...string) {
	t.Helper()
	results, err := l.Recall(subject, ns, q)
	if err != nil || len(results) != len(want) {
		t.Fatalf("recall %q: %v %v, want %v", q, results, err, want)
	}
	for i, r := range results {
		if r.SubjectID != subject || r.Provenance.Source != subject || r.Provenance.SourceID == "" ||
			r.Provenance.Version == 0 || text(r) != want[i] {
			t.Fatalf("incorrect attribution: %+v", r)
		}
	}
}

func command(id, action string) RevisionRequest {
	return RevisionRequest{SubjectID: SubjectUser, Namespace: NamespaceEvent, EventID: id, Revision: 1, Action: action}
}

func TestDifferentViewsAcrossSessions(t *testing.T) {
	dir := t.TempDir()
	l := openTestLedger(t, dir)
	chat(t, l, "first", "我喜欢路线 A", "我喜欢路线 B，你答应明天出门了。")
	if _, err := AppendChatTurn(l, ChatTurnInput{Envelope: protocol.Envelope{EventID: "story"}, UserMessage: "路线 C", Fictional: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Append(Record{SubjectID: SubjectCharacter, Namespace: NamespaceEvent, EventID: "canon",
		Provenance: &Provenance{Source: SourceCharacter, Domain: Canon}, Payload: map[string]any{"text": "路线 D"}}); err != nil {
		t.Fatal(err)
	}
	p := Projection{SubjectID: SubjectUser, EventID: "first", Revision: 1, Claim: Fact}
	if _, err := l.ProjectMemory(p); err != nil {
		t.Fatal(err)
	}
	p.Text = "明天出门"
	if _, err := l.ProjectMemory(p); err == nil {
		t.Fatal("assistant text promoted to a user fact")
	}
	p.Claim = Inference
	if _, err := l.ProjectMemory(p); err != nil {
		t.Fatal(err)
	}
	p.Claim = Fact
	p.Text = ""
	p.EventID = "story"
	if _, err := l.ProjectMemory(p); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = openTestLedger(t, dir)
	chat(t, l, "new", "换个话题", "好")
	mustRecall(t, l, SubjectUser, NamespaceEvent, "路线", "我喜欢路线 A")
	mustRecall(t, l, SubjectCharacter, NamespaceEvent, "路线", "我喜欢路线 B，你答应明天出门了。")
	mustRecall(t, l, SubjectUser, NamespaceMemory, "路线", "我喜欢路线 A")
	mustRecall(t, l, SubjectUser, NamespaceMemory, "明天")
	mustRecall(t, l, SubjectUser, NamespaceEvent, "出门")
	mustRecall(t, l, SubjectCharacter, NamespaceMemory, "路线")
	withoutHistory := openTestLedger(t, t.TempDir())
	chat(t, withoutHistory, "new", "换个话题", "好")
	mustRecall(t, withoutHistory, SubjectUser, NamespaceEvent, "路线")
	t.Log("synthetic replay: cross-subject leaks=0, attribution errors=0/3, sourced=3/3, control hits=0")
}

func TestReviseInvalidatesProjectionsAndErasesBothViews(t *testing.T) {
	dir := t.TempDir()
	l := openTestLedger(t, dir)
	chat(t, l, "first", "私密原文", "可能复述的助手原文")
	chat(t, l, "second", "被代替的原文", "独立观点")
	p := Projection{SubjectID: SubjectUser, EventID: "first", Revision: 1, Claim: Fact}
	if _, err := l.ProjectMemory(p); err != nil {
		t.Fatal(err)
	}
	p.SubjectID = SubjectCharacter
	if _, err := l.ProjectMemory(p); err != nil {
		t.Fatal(err)
	}
	c := command("first", "correct")
	c.Text = "纠正后的新内容"
	for _, bad := range [][]string{{"first"}, {"missing"}, {"second", "second"}, {"second", "missing"}} {
		c.ReplaceIDs = bad
		if _, err := l.Revise(c); err == nil {
			t.Fatalf("accepted replace_ids %q", bad)
		}
	}
	mustRecall(t, l, SubjectUser, NamespaceEvent, "原文", "被代替的原文", "私密原文")
	c.ReplaceIDs = []string{"second"}
	fixed, err := l.Revise(c)
	if err != nil || fixed.Revision != 2 || fixed.Provenance.Version != 2 || fixed.ConsentGeneration != 1 {
		t.Fatalf("correct: %+v %v", fixed, err)
	}
	if _, err := l.Revise(c); !errors.Is(err, errConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	p.SubjectID = SubjectUser
	if _, err := l.ProjectMemory(p); !errors.Is(err, errConflict) {
		t.Fatalf("stale projection: %v", err)
	}
	mustRecall(t, l, SubjectUser, NamespaceEvent, "原文")
	mustRecall(t, l, SubjectUser, NamespaceMemory, "原文")
	mustRecall(t, l, SubjectCharacter, NamespaceMemory, "原文", "可能复述的助手原文")
	mustRecall(t, l, SubjectCharacter, NamespaceEvent, "独立观点", "独立观点")
	p.Revision = 2
	if _, err := l.ProjectMemory(p); err != nil {
		t.Fatal(err)
	}
	mustRecall(t, l, SubjectUser, NamespaceMemory, "新内容", c.Text)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = openTestLedger(t, dir)
	d := command("first", "delete")
	d.Revision = 2
	deleted, err := l.Revise(d)
	if err != nil || deleted.Status != Deleted || deleted.ConsentGeneration != 2 || deleted.Payload != nil || deleted.SessionID != "" {
		t.Fatalf("delete: %+v %v", deleted, err)
	}
	chat(t, l, "after", "追加成功", "继续")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = openTestLedger(t, dir)
	for _, s := range []string{"原文", "新内容", "s-first"} {
		if bytes.Contains(mustRead(t, l.Path()), []byte(s)) {
			t.Fatalf("private content on disk: %s", s)
		}
	}
	for _, subject := range []string{SubjectUser, SubjectCharacter} {
		for _, ns := range []string{NamespaceMemory, NamespaceEvent} {
			mustRecall(t, l, subject, ns, "原文")
			mustRecall(t, l, subject, ns, "新内容")
			recs, err := l.List(Filter{SubjectID: subject, Namespace: ns, Status: Deleted})
			if err != nil || len(recs) == 0 {
				t.Fatalf("missing tombstone %s %s: %v", subject, ns, err)
			}
		}
	}
	mustRecall(t, l, SubjectUser, NamespaceEvent, "成功", "追加成功")
	if views, err := l.Get("first"); err != nil || len(views) != 0 {
		t.Fatalf("revived: %+v %v", views, err)
	}
	if _, err := l.Append(Record{SubjectID: SubjectUser, EventID: "first", Namespace: NamespaceEvent}); !errors.Is(err, errConflict) {
		t.Fatalf("replayed append: %v", err)
	}
	if _, err := l.ProjectMemory(p); !errors.Is(err, errConflict) {
		t.Fatalf("replayed projection: %v", err)
	}
}

func TestValidityFiltersAndDraftRestart(t *testing.T) {
	dir := t.TempDir()
	l := openTestLedger(t, dir)
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	for _, status := range []string{Draft, Pending, Expired, Active} {
		r := Record{SubjectID: SubjectUser, Namespace: NamespaceEvent, EventID: status, CreatedAt: now.Add(-2 * time.Hour),
			Provenance: &Provenance{Source: SubjectUser}, Payload: map[string]any{"text": "正文" + status}}
		switch status {
		case Draft:
			r.Status = Draft
		case Pending:
			r.ValidFrom = now.Add(time.Hour)
		case Expired:
			r.ValidUntil = &past
		}
		out, err := l.Append(r)
		if err != nil {
			t.Fatal(err)
		}
		if status == Expired && out.at(past).Status != Expired {
			t.Fatal("valid_until boundary included")
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = openTestLedger(t, dir)
	for status, n := range map[string]int{"": 1, "all": 4, Active: 1, Draft: 1, Pending: 1, Expired: 1} {
		rows, err := l.List(Filter{SubjectID: SubjectUser, Namespace: NamespaceEvent, Status: status})
		if err != nil || len(rows) != n {
			t.Fatalf("status=%q rows=%v err=%v", status, rows, err)
		}
		for _, r := range rows {
			if r.Status != Active && r.Payload != nil {
				t.Fatalf("inactive payload: %+v", r)
			}
		}
	}
	mustRecall(t, l, SubjectUser, NamespaceEvent, "正文", "正文active")
	if _, err := l.Revise(command(Draft, "correct")); err == nil {
		t.Fatal("restored draft")
	}
	if _, err := l.ProjectMemory(Projection{SubjectID: SubjectUser, EventID: Active, Revision: 1, Claim: Fact}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Revise(command(Active, "expire")); err != nil {
		t.Fatal(err)
	}
	mustRecall(t, l, SubjectUser, NamespaceMemory, "正文")
	if _, err := l.Revise(command(Active, "correct")); err == nil {
		t.Fatal("restored expired")
	}
}

func TestRejectAttributionForgeryAndAliasedPayload(t *testing.T) {
	l := openTestLedger(t, t.TempDir())
	for _, p := range []Provenance{{Source: SourceCharacter}, {Source: SourceEngine, Claim: Fact}, {Source: SourceUser, Domain: Interaction, Fictional: true}, {Source: SourceUser, Domain: Canon}, {Source: SourceUser, SourceID: "other"}} {
		if _, err := l.Append(Record{SubjectID: SubjectUser, Namespace: NamespaceEvent, EventID: "forged", Provenance: &p}); err == nil {
			t.Fatalf("accepted %+v", p)
		}
	}
	if _, err := l.Append(Record{SubjectID: SubjectUser, Namespace: NamespaceEvent, EventID: "bad-role", Payload: map[string]any{"role": "assistant"}}); err == nil {
		t.Fatal("forged role")
	}
	if _, err := l.Append(Record{SubjectID: SubjectUser, Namespace: NamespaceMemory, EventID: "claim", Provenance: &Provenance{Source: SubjectUser}, Payload: map[string]any{"text": "未经投影的承诺"}}); err == nil {
		t.Fatal("memory bypassed source validation")
	}
	nested := map[string]any{"value": "original"}
	stored, err := l.Append(Record{SubjectID: SubjectUser, Namespace: NamespaceEvent, EventID: "legacy", Payload: map[string]any{"text": "无来源", "tags": []any{nested}}})
	if err != nil {
		t.Fatal(err)
	}
	nested["value"] = "changed"
	stored.Payload["tags"].([]any)[0].(map[string]any)["value"] = "changed again"
	views, err := l.Get("legacy")
	if err != nil || strings.Contains(mustJSON(views), "changed") {
		t.Fatalf("alias: %v %v", views, err)
	}
	mustRecall(t, l, SubjectUser, NamespaceEvent, "无来源")
}

func TestConcurrentRevisionAndFailedRewrite(t *testing.T) {
	l := openTestLedger(t, t.TempDir())
	chat(t, l, "shared", "原话", "答复")
	c := command("shared", "correct")
	c.Text = "新话"
	originalPath := l.path
	l.path = filepath.Join(l.dir, "missing", "events.jsonl")
	if _, err := l.Revise(c); err == nil {
		t.Fatal("unexpected commit")
	}
	l.path = originalPath
	mustRecall(t, l, SubjectUser, NamespaceEvent, "原话", "原话")
	const writers = 8
	outcomes := make(chan error, writers)
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := l.Revise(c); outcomes <- err }()
	}
	wg.Wait()
	close(outcomes)
	commits := 0
	for err := range outcomes {
		if err == nil {
			commits++
		} else if !errors.Is(err, errConflict) {
			t.Error(err)
		}
	}
	if commits != 1 {
		t.Fatalf("commits=%d", commits)
	}
	mustRecall(t, l, SubjectUser, NamespaceEvent, "新话", "新话")
}

func TestStaleProjectionOnDiskFailsClosed(t *testing.T) {
	dir := t.TempDir()
	l := openTestLedger(t, dir)
	chat(t, l, "first", "撤回", "")
	old, err := l.ProjectMemory(Projection{SubjectID: SubjectUser, EventID: "first", Revision: 1, Claim: Fact})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Revise(command("first", "delete")); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	old.EventID = "new-stale-copy"
	f, err := os.OpenFile(l.Path(), os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(f).Encode(old); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if again, err := Open(dir); err == nil {
		_ = again.Close()
		t.Fatal("recovered stale projection")
	}
}

func TestProjectionDeletionRevokesSharedSource(t *testing.T) {
	l := openTestLedger(t, t.TempDir())
	chat(t, l, "event", "隐私", "复述")
	p := Projection{SubjectID: SubjectUser, EventID: "event", Revision: 1, Claim: Fact}
	m, err := l.ProjectMemory(p)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := l.ProjectMemory(p)
	if err != nil || m.EventID != retry.EventID {
		t.Fatalf("duplicate projection: %+v %v", retry, err)
	}
	req := command(m.EventID, "delete")
	req.Namespace = NamespaceMemory
	if _, err := l.Revise(req); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ProjectMemory(p); !errors.Is(err, errConflict) {
		t.Fatalf("reprojected: %v", err)
	}
	if views, err := l.Get("event"); err != nil || len(views) != 0 {
		t.Fatalf("source survived: %v %v", views, err)
	}
}

func BenchmarkRecallMiss(b *testing.B) {
	l := &Ledger{}
	for i := 0; i < 10000; i++ {
		l.records = append(l.records, normalize(Record{SubjectID: SubjectUser, Namespace: NamespaceEvent, EventID: fmt.Sprint(i),
			Provenance: &Provenance{Source: SourceUser}, Payload: map[string]any{"text": "合成的观点记录"}}))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if rows, err := l.Recall(SubjectUser, NamespaceEvent, "不存在"); err != nil || len(rows) != 0 {
			b.Fatal(err)
		}
	}
}
