package approval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func start(t testing.TB) *Service {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func draft(s *Service, t testing.TB, call string) Proposal {
	t.Helper()
	hash, err := s.BaseSHA256()
	if err != nil {
		t.Fatal(err)
	}
	return Proposal{Owner: owner, SessionID: "session", RunID: "run", ToolCallID: call,
		Goal: "Rework the ending", Text: "灯熄灭了。\n" + call, BaseSHA256: hash}
}

func submit(s *Service, t testing.TB, p Proposal) Binding {
	t.Helper()
	b, err := s.Propose(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func request(s *Service, path string, data any) *httptest.ResponseRecorder {
	body, _ := json.Marshal(data)
	req := httptest.NewRequest("POST", path, bytes.NewReader(body))
	if data == nil {
		req.Method = "GET"
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	return w
}

func result(s *Service, t testing.TB, path string, data any, status int) view {
	t.Helper()
	w := request(s, path, data)
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s got HTTP %d, want %d", path, w.Code, status)
	}
	var v view
	if status == 200 && json.Unmarshal(w.Body.Bytes(), &v) != nil {
		t.Fatal("invalid snapshot")
	}
	return v
}

func TestPreviewReviewAndEdit(t *testing.T) {
	dir := t.TempDir()
	var notified []string
	s, err := OpenWithObserver(dir, func(id string, at time.Time, kind string) {
		if _, err := os.Stat(filepath.Join(dir, "approval", target)); err != nil || at.IsZero() || kind != "story" {
			t.Error("premature notice")
		}
		notified = append(notified, id)
	})
	if err != nil {
		t.Fatal(err)
	}
	p := draft(s, t, "one")
	b := submit(s, t, p)
	if _, err := s.Propose(p); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate host proposal", err)
	}
	v := result(s, t, "/", nil, 200)
	if v.Target != "approval/story.txt" || v.Story != "" || len(v.Pending) != 1 || v.Pending[0].Text != p.Text ||
		v.Pending[0].Binding != b || v.Audit[0].Episode != nil || len(notified) != 0 {
		t.Fatal("incorrect preview")
	}
	data, err := os.ReadFile(filepath.Join(s.path, auditFile))
	if err != nil || bytes.Contains(data, []byte("灯熄灭了")) || bytes.Contains(data, []byte(p.Goal)) {
		t.Fatal("draft in audit")
	}
	fields := []func(*Binding){
		func(k *Binding) { k.ID += "x" }, func(k *Binding) { k.Owner = "other" },
		func(k *Binding) { k.SessionID += "x" }, func(k *Binding) { k.RunID += "x" },
		func(k *Binding) { k.ToolCallID += "x" }, func(k *Binding) { k.Digest += "x" },
	}
	for _, change := range fields {
		wrong := b
		change(&wrong)
		result(s, t, "/approve", wrong, 409)
	}
	if _, err := os.Lstat(filepath.Join(s.path, target)); !os.IsNotExist(err) {
		t.Fatal("write before consent")
	}
	other := submit(s, t, draft(s, t, "other"))
	v = result(s, t, "/approve", b, 200)
	if len(v.Pending) != 0 || v.Story != p.Text || v.Base != digest(p.Text) || v.Audit[0].Status != "saved" ||
		v.Audit[0].Episode == nil || len(notified) != 1 || v.Audit[0].Episode.ID != notified[0] || v.Audit[1].Status != "superseded" {
		t.Fatal("invalid commitment")
	}
	result(s, t, "/approve", other, 409)
	result(s, t, "/approve", b, 409)
	edit := submission{Goal: "Add a note", Text: p.Text + "\n亮起另一盏灯。", Base: p.BaseSHA256}
	result(s, t, "/propose", edit, 409)
	edit.Base = v.Base
	v = result(s, t, "/propose", edit, 200)
	if v.Story != p.Text || v.Pending[0].Source != "manual" {
		t.Fatal("manual submit changed story")
	}
	result(s, t, "/approve", v.Pending[0].Binding, 200)
	if len(notified) != 2 {
		t.Fatal("wrong observer count")
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	v = result(reopened, t, "/", nil, 200)
	if v.Story != edit.Text || v.Audit[2].Episode == nil || v.Audit[2].Episode.Goal != edit.Goal {
		t.Fatal("edit lost on restart")
	}
	if _, err := reopened.Propose(p); !errors.Is(err, ErrConflict) {
		t.Fatal("call replay after restart")
	}
	result(reopened, t, "/approve", b, 409)
}

func TestApprovalRace(t *testing.T) {
	var hits atomic.Int32
	s, err := OpenWithObserver(t.TempDir(), func(string, time.Time, string) { hits.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	b := submit(s, t, draft(s, t, "one"))
	codes := make(chan int, 32)
	for range cap(codes) {
		go func() { codes <- request(s, "/approve", b).Code }()
	}
	saved := 0
	for range cap(codes) {
		switch <-codes {
		case 200:
			saved++
		case 409:
		default:
			t.Fatal("unexpected status")
		}
	}
	if saved != 1 || hits.Load() != 1 {
		t.Fatalf("saved %d, observed %d", saved, hits.Load())
	}
}

func TestRejectCancelExpiryAndRestart(t *testing.T) {
	s := start(t)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	for i, path := range []string{"/reject", "/cancel"} {
		b := submit(s, t, draft(s, t, fmt.Sprint(i)))
		result(s, t, path, b, 200)
		result(s, t, "/approve", b, 409)
	}
	b := submit(s, t, draft(s, t, "cancel"))
	if s.CancelRun("different", "session", "run") == nil || s.CancelRun(owner, "session", "other") != nil || len(s.drafts) != 1 {
		t.Fatal("scope")
	}
	if err := s.CancelRun(owner, "session", "run"); err != nil {
		t.Fatal(err)
	}
	result(s, t, "/approve", b, 409)
	b = submit(s, t, draft(s, t, "expire"))
	now = now.Add(lifetime)
	result(s, t, "/approve", b, 409)
	b = submit(s, t, draft(s, t, "restart"))
	reopened, err := Open(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	result(reopened, t, "/approve", b, 409)
	v := result(reopened, t, "/", nil, 200)
	if v.Story != "" || len(v.Pending) != 0 {
		t.Fatal("draft survived")
	}
	for i, status := range []string{"rejected", "cancelled", "cancelled", "expired", "cancelled"} {
		if v.Audit[i].Status != status || v.Audit[i].Episode != nil {
			t.Fatal(i, v.Audit[i])
		}
	}
}

func TestNoOverwriteOfUnknownOrChangedFile(t *testing.T) {
	s := start(t)
	p := draft(s, t, "original")
	b := submit(s, t, p)
	result(s, t, "/approve", b, 200)
	b = submit(s, t, draft(s, t, "replacement"))
	file := filepath.Join(s.path, target)
	if err := os.WriteFile(file, []byte("external changes"), 0600); err != nil {
		t.Fatal(err)
	}
	result(s, t, "/approve", b, 409)
	v := result(s, t, "/", nil, 200)
	if !v.Blocked || v.Story != "" || v.Audit[1].Episode != nil || v.Audit[1].Status != "failed" {
		t.Fatal("changed file accepted")
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "external changes" {
		t.Fatal("changed file overwritten")
	}
	if err := os.WriteFile(file, []byte(p.Text), 0600); err != nil {
		t.Fatal(err)
	}
	result(s, t, "/approve", b, 409)
	if _, err := s.Propose(p); !errors.Is(err, ErrConflict) {
		t.Fatal("duplicate tool call")
	}

	s = start(t)
	if err := os.WriteFile(filepath.Join(s.path, target), []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	v = result(s, t, "/", nil, 200)
	if !v.Blocked || v.Story != "" {
		t.Fatal("unmanaged file imported")
	}
}

func TestUnsafePathsAndBrokenJournal(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "approval")); err != nil {
		t.Skip("symlinks unavailable")
	}
	if _, err := Open(dir); err == nil {
		t.Fatal("accepted workspace link")
	}
	s := start(t)
	b := submit(s, t, draft(s, t, "link"))
	if err := os.Symlink(filepath.Join(outside, target), filepath.Join(s.path, target)); err != nil {
		t.Fatal(err)
	}
	result(s, t, "/approve", b, 409)
	if _, err := os.Stat(filepath.Join(outside, target)); !os.IsNotExist(err) {
		t.Fatal("escaped")
	}
	s = start(t)
	b = submit(s, t, draft(s, t, "corrupt"))
	if err := os.WriteFile(filepath.Join(s.path, auditFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	result(s, t, "/approve", b, 503)
	if _, err := os.Stat(filepath.Join(s.path, target)); !os.IsNotExist(err) {
		t.Fatal("wrote without journal")
	}
	if _, err := Open(filepath.Dir(s.path)); err == nil {
		t.Fatal("reset invalid journal")
	}
}

func TestInterruptedGrantNeverReplayed(t *testing.T) {
	s := start(t)
	p := draft(s, t, "interrupted")
	b := submit(s, t, p)
	// Simulate a process exit between the story rename and final journal.
	now := time.Now().UTC()
	s.audit[0].Status, s.audit[0].Resolved = "writing", &now
	data, _ := json.Marshal(s.audit)
	if err := os.WriteFile(filepath.Join(s.path, auditFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.path, target), []byte(p.Text), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	result(reopened, t, "/approve", b, 409)
	v := result(reopened, t, "/", nil, 200)
	if !v.Blocked || v.Audit[0].Status != "unknown" || v.Audit[0].Episode != nil {
		t.Fatal("invented success")
	}
}

func TestBoundedInputAndWhitelist(t *testing.T) {
	s := start(t)
	for _, tc := range []struct {
		path, body, media string
		code              int
	}{
		{"/propose", `{"path":"../out"}`, "application/json", 400},
		{"/propose", `{"owner":"local"}`, "application/json", 400},
		{"/approve", `{"text":"replacement"}`, "application/json", 400},
		{"/approve", "{} {}", "application/json", 400},
		{"/propose", "{}", "text/plain", 415},
		{"/propose", strings.Repeat("x", 256<<10+1), "application/json", 413},
		{"/approve?token=bad", "{}", "application/json", 400},
		{"/publish", "{}", "application/json", 404},
	} {
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.media)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%s want %d, got %d", tc.path, tc.code, w.Code)
		}
	}
	for _, bad := range []string{"  ", "\x00", "\u202Ehidden", "\xff", strings.Repeat("x", maxText+1)} {
		p := draft(s, t, "bad")
		p.Text = bad
		if _, err := s.Propose(p); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid story accepted")
		}
	}
	p := draft(s, t, "no")
	p.Owner = "another"
	if _, err := s.Propose(p); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid owner accepted")
	}
	for i := range maxPending {
		submit(s, t, draft(s, t, fmt.Sprint(i)))
	}
	if _, err := s.Propose(draft(s, t, "limit")); !errors.Is(err, ErrLimit) {
		t.Fatal("pending cap")
	}
}

func TestWebAgainstHTTP(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	s := start(t)
	api := http.StripPrefix("/v1/approval", s.Handler())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer approval-test-only" {
			http.Error(w, "unauthorized", 401)
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer server.Close()
	out, err := exec.Command(node, "../../apps/web/approval_test.js", server.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	t.Log(string(out))
}

func BenchmarkReview(b *testing.B) {
	s := start(b)
	p := draft(s, b, "large")
	p.Text = strings.Repeat("x", maxText)
	result(s, b, "/approve", submit(s, b, p), 200)
	b.SetBytes(maxText)
	b.ReportAllocs()
	for b.Loop() {
		if request(s, "/", nil).Code != 200 {
			b.Fatal("review failed")
		}
	}
}
