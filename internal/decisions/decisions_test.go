package decisions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var noon = time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

func openTest(t *testing.T, dir string, now *time.Time) *service {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // deterministic worker ticks except the real timer integration test
	h, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := h.(*service)
	svc.now = func() time.Time { return *now }
	return svc
}

func request(t *testing.T, h http.Handler, method, path string, body any, status int) view {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if literal, ok := body.(string); ok {
		raw = []byte(literal)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, bytes.NewReader(raw)))
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %s: want %d, got %d %s", method, path, status, w.Code, w.Body.String())
	}
	var v view
	if status == 200 {
		if err := json.NewDecoder(w.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func allowed() preferences {
	return preferences{Mode: "friend", Enabled: true, TimeZone: "UTC", DailyLimit: 3}
}

func schedule(t *testing.T, h http.Handler, due time.Time) string {
	t.Helper()
	v := request(t, h, "POST", "/reminders", map[string]any{"text": "测试提醒", "due_at": due}, 200)
	return v.Reminders[len(v.Reminders)-1].ID
}

func TestWorkerPersistsOnce(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	request(t, h, "PUT", "/preferences", allowed(), 200)
	id := schedule(t, h, time.Now().Add(500*time.Millisecond))
	deadline := time.Now().Add(5 * time.Second)
	for {
		v := request(t, h, "GET", "/", nil, 200)
		if len(v.Inbox) == 1 && v.Inbox[0].ID == id && v.Inbox[0].Text == "测试提醒" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker did not deliver")
		}
		time.Sleep(30 * time.Millisecond)
	}
	cancel()
	later := time.Now().Add(time.Hour)
	reopened := openTest(t, dir, &later)
	reopened.tick()
	v := request(t, reopened, "GET", "/", nil, 200)
	if len(v.Reminders) != 0 || len(v.Inbox) != 1 || v.Budget.Used != 1 || v.Preferences.Mode != "friend" {
		t.Fatalf("restart: %+v", v)
	}
	info, err := os.Stat(reopened.path)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("insecure file: %v %v", info, err)
	}
}

func TestRecheckAndNoBacklog(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		modify       func(*preferences)
	}{
		{"pause", "paused", func(p *preferences) { p.Mode = "paused" }},
		{"dnd", "dnd", func(p *preferences) { p.DND = true }},
		{"overnight", "dnd", func(p *preferences) { p.QuietFrom = "21:00"; p.QuietTo = "06:00"; p.TimeZone = "Asia/Tokyo" }},
		{"no budget", "daily_limit", func(p *preferences) { p.DailyLimit = 0 }},
		{"disable", "", func(p *preferences) { p.Enabled = false }},
		{"cancel", "", func(*preferences) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := noon
			s := openTest(t, t.TempDir(), &now)
			p := allowed()
			request(t, s, "PUT", "/preferences", p, 200)
			id := schedule(t, s, now.Add(time.Minute))
			tc.modify(&p)
			request(t, s, "PUT", "/preferences", p, 200)
			if tc.name == "cancel" {
				request(t, s, "POST", "/cancel", map[string]string{"id": id}, 200)
			}
			now = now.Add(time.Minute)
			s.tick()
			v := request(t, s, "GET", "/", nil, 200)
			if tc.reason == "" && len(v.Reminders) != 0 {
				t.Fatal("revocation failed")
			}
			if tc.reason != "" && (len(v.Reminders) != 1 || v.Reminders[0].Skipped != tc.reason) {
				t.Fatalf("%+v", v)
			}
			request(t, s, "PUT", "/preferences", allowed(), 200)
			now = now.Add(day)
			s.tick()
			if len(s.data.Inbox) != 0 || len(s.data.Usage) != 0 {
				t.Fatal("unexpected catch-up")
			}
		})
	}
}

func TestConsentCooldownAndClear(t *testing.T) {
	now := noon
	dir := t.TempDir()
	s := openTest(t, dir, &now)
	if err := ObserveChat(s, "not-recorded", now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path); !os.IsNotExist(err) {
		t.Fatal("opt-out recorded")
	}
	p := allowed()
	p.Invitations = true
	request(t, s, "PUT", "/preferences", p, 200)
	if err := ObserveChat(s, "chat-A", now); err != nil {
		t.Fatal(err)
	}
	if err := ObserveChat(s, "chat-A", now); err != nil {
		t.Fatal(err)
	}
	v := request(t, s, "GET", "/", nil, 200)
	if len(v.Inbox) != 1 || v.Inbox[0].Answer != "pending" || v.Inbox[0].Source != "chat-A" {
		t.Fatalf("invite: %+v", v)
	}
	friendText := v.Inbox[0].Text
	answer := map[string]string{"id": v.Inbox[0].ID, "answer": "decline"}
	request(t, s, "POST", "/respond", answer, 200)
	answer["answer"] = "accept"
	request(t, s, "POST", "/respond", answer, 409)
	v = request(t, s, "DELETE", "/", nil, 200)
	if v.Preferences.Enabled || len(v.Inbox) != 0 || v.Last != nil || v.Budget.Used != 1 {
		t.Fatalf("bad clear: %+v", v)
	}
	raw, err := os.ReadFile(s.path)
	if err != nil || bytes.Contains(raw, []byte("chat-A")) {
		t.Fatalf("clear left event evidence: %v", err)
	}
	now = now.Add(day)
	s = openTest(t, dir, &now)
	p.Mode = "romantic"
	request(t, s, "PUT", "/preferences", p, 200)
	if err := ObserveChat(s, "chat-B", now); err != nil {
		t.Fatal(err)
	}
	if s.data.Last.Actual.Reason != "cooldown" || len(s.data.Inbox) != 0 {
		t.Fatal("clearing reset cooldown")
	}
	now = now.Add(2 * day)
	if err := ObserveChat(s, "chat-C", now); err != nil {
		t.Fatal(err)
	}
	if len(s.data.Inbox) != 1 || s.data.Inbox[0].Text == friendText {
		t.Fatal("explicit mode not applied")
	}
	answer["id"] = s.data.Inbox[0].ID
	v = request(t, s, "POST", "/respond", answer, 200)
	if v.Inbox[0].Answer != "accept" || v.Budget.Used != 1 {
		t.Fatal("accept should only record consent")
	}
	request(t, s, "POST", "/respond", answer, 409)
}

func TestInvitationRevokedOrExpired(t *testing.T) {
	for _, expired := range []bool{false, true} {
		now := noon
		s := openTest(t, t.TempDir(), &now)
		p := allowed()
		p.Invitations = true
		request(t, s, "PUT", "/preferences", p, 200)
		if err := ObserveChat(s, "chat", now); err != nil {
			t.Fatal(err)
		}
		answer := map[string]string{"id": s.data.Inbox[0].ID, "answer": "accept"}
		if expired {
			now = now.Add(inviteLifetime)
		} else {
			p.Mode = "paused"
			request(t, s, "PUT", "/preferences", p, 200)
			p.Mode = "friend"
			request(t, s, "PUT", "/preferences", p, 200)
		}
		request(t, s, "POST", "/respond", answer, 409)
		s.tick()
		if s.data.Inbox[0].Answer == "pending" {
			t.Fatal("stale invitation")
		}
	}
}

func TestHistoryReplayAndQuietBaseline(t *testing.T) {
	for _, topic := range []string{"reading", "story"} {
		now := noon
		s := openTest(t, t.TempDir(), &now)
		p := allowed()
		p.Suggestions = true
		request(t, s, "PUT", "/preferences", p, 200)
		if err := ObserveChat(s, "chat", now); err != nil {
			t.Fatal(err)
		}
		if len(s.data.Inbox) != 0 {
			t.Fatal("invitation permission missing")
		}
		if err := ObserveActivity(s, "p1", now, topic); err != nil {
			t.Fatal(err)
		}
		if err := ObserveActivity(s, "p1", now, topic); err != nil {
			t.Fatal(err)
		}
		if len(s.data.Progress) != 1 || len(s.data.Inbox) != 0 {
			t.Fatal("duplicate counted")
		}
		now = now.Add(time.Minute)
		if err := ObserveActivity(s, "p2", now, topic); err != nil {
			t.Fatal(err)
		}
		v := request(t, s, "GET", "/", nil, 200)
		if v.Last.Actual.Topic != topic || v.Last.Actual.Source != "p1" || v.Last.WithoutHistory.Action != "wait" ||
			len(v.Inbox) != 1 || v.Preferences.Mode != "friend" {
			t.Fatalf("bad ablation: %+v", v.Last)
		}
		if err := ObserveActivity(s, "p3", now, topic); err != nil {
			t.Fatal(err)
		}
		if s.data.Last.Actual.Reason != "repeat_topic" {
			t.Fatal("duplicate intent")
		}
		for _, tc := range []struct {
			age   time.Duration
			limit int
		}{{time.Hour, 2}, {day, 1}, {7 * day, 0}} {
			now = noon.Add(tc.age)
			if got := s.snapshot(now).Budget.AutomaticLimit; got != tc.limit {
				t.Fatalf("age %s: limit %d", tc.age, got)
			}
		}
		for i := 0; i < 2; i++ {
			if err := ObserveActivity(s, fmt.Sprint(i), now, topic); err != nil {
				t.Fatal(err)
			}
		}
		if len(s.data.Inbox) != 1 || s.data.Last.Actual.Reason != "soft_limit" {
			t.Fatal("silent baseline violated")
		}
		if err := ObserveChat(s, "return", now); err != nil {
			t.Fatal(err)
		}
		if s.snapshot(now).Budget.AutomaticLimit != 2 {
			t.Fatal("chat did not restore soft budget")
		}
		t.Logf("topic=%s action=%s no_history=%s source=%s repeated=0 idle_deliveries=0", topic, v.Last.Actual.Action, v.Last.WithoutHistory.Action, v.Last.Actual.Source)
	}
}

func TestHardLimitConcurrentTicksAndFailedCommit(t *testing.T) {
	now := noon
	s := openTest(t, t.TempDir(), &now)
	request(t, s, "PUT", "/preferences", allowed(), 200)
	for i := 0; i < 6; i++ {
		schedule(t, s, now.Add(time.Minute))
	}
	now = now.Add(time.Minute)
	good := s.path
	s.path = filepath.Join(t.TempDir(), "missing", "state.json")
	for i := 0; i < maxRetries+2; i++ {
		s.tick()
	}
	if s.failures != maxRetries || !s.snapshot(now).NeedsAttention || len(s.data.Inbox) != 0 || len(s.data.Usage) != 0 {
		t.Fatal("failed commit escaped or retry bound broken")
	}
	s.path = good
	s.tick()
	if len(s.data.Inbox) != 0 {
		t.Fatal("unattended retry")
	}
	request(t, s, "POST", "/retry", nil, 200)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.tick()
			s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		}()
	}
	wg.Wait()
	v := request(t, s, "GET", "/", nil, 200)
	if len(v.Inbox) != 3 || len(v.Reminders) != 3 || v.Budget.Used != 3 || v.NeedsAttention {
		t.Fatalf("budget: %+v", v)
	}
	for _, r := range v.Reminders {
		if r.Skipped != "daily_limit" {
			t.Fatal(r)
		}
	}
	request(t, s, "POST", "/cancel", map[string]string{"id": v.Inbox[0].ID}, 200)
	if s.snapshot(now).Budget.Used != 3 {
		t.Fatal("dismissal bypassed limit")
	}
}

func TestRejectInvalidInput(t *testing.T) {
	now := noon
	s := openTest(t, t.TempDir(), &now)
	for _, body := range []string{
		`{"mode":"model","time_zone":"UTC"}`, `{"mode":"friend","time_zone":"UTC","daily_limit":9}`,
		`{"mode":"friend","time_zone":"unknown"}`, `{"mode":"friend","time_zone":"UTC","quiet_from":"22:00"}`,
		`{"mode":"friend","time_zone":"UTC","send":true}`, `{"mode":"friend","time_zone":"UTC"} {}`,
		strings.Repeat(" ", 9000) + `{}`,
	} {
		request(t, s, "PUT", "/preferences", body, 400)
	}
	request(t, s, "GET", "/?access_token=synthetic", nil, 400)
	request(t, s, "POST", "/reminders", map[string]any{"text": "x", "due_at": now.Add(day)}, 409)
	request(t, s, "POST", "/reminders", map[string]any{"text": "x", "due_at": now}, 400)
	request(t, s, "POST", "/respond", `{"id":"x","answer":"dial"}`, 400)
	if ObserveActivity(s, "x", now, "invented") == nil {
		t.Fatal("invalid event accepted")
	}
	if err := os.WriteFile(s.path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(context.Background(), filepath.Dir(filepath.Dir(s.path))); err == nil {
		t.Fatal("corrupt state opened")
	}
}

func BenchmarkDecisionAtCapacity(b *testing.B) {
	s := state{Preferences: allowed(), LastChat: event{At: noon}}
	s.Preferences.Suggestions = true
	for i := 0; i < maxEntries; i++ {
		s.Progress = append(s.Progress, event{ID: fmt.Sprint(i), Kind: "reading", At: noon})
	}
	e := event{Kind: "reading", ID: "progress", At: noon}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if s.choose(noon, e).Action != "explore" {
			b.Fatal("unexpected plan")
		}
	}
}
