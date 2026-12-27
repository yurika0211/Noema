package decisions

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestModeAndSessionBoundary(t *testing.T) {
	now := noon
	s := openTest(t, t.TempDir(), &now)
	if Mode(nil) != "" || Mode(http.NotFoundHandler()) != "" || Mode(s) != "" {
		t.Fatal("unexpected default mode")
	}
	if ReadyInvitation(nil) != nil || CallAllowed(nil, "") {
		t.Fatal("unknown controller authorized")
	}
	if err := ObserveSessionChat(s, "chat", "", now); err == nil {
		t.Fatal("missing session accepted")
	}
	if err := ObserveSessionChat(s, "chat", strings.Repeat("s", 257), now); err == nil {
		t.Fatal("oversize session accepted")
	}
	p := allowed()
	for _, mode := range []string{"romantic", "friend", "paused"} {
		p.Mode = mode
		request(t, s, "PUT", "/preferences", p, 200)
		if Mode(s) != mode {
			t.Fatalf("mode: %q", Mode(s))
		}
	}
	request(t, s, "PUT", "/preferences", allowed(), 200)
	if err := ObserveSessionChat(s, "chat", "synthetic-private-id", now); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.path)
	if err != nil || bytes.Contains(b, []byte("synthetic-private-id")) {
		t.Fatal("session persisted outside invitation")
	}
	request(t, s, "DELETE", "/", nil, 200)
	if Mode(s) != "" {
		t.Fatal("cleared mode still available")
	}
}

func accepted(t *testing.T, now *time.Time, dir string) (*service, string) {
	t.Helper()
	s := openTest(t, dir, now)
	p := allowed()
	p.Invitations = true
	p.DailyLimit = 1
	request(t, s, "PUT", "/preferences", p, 200)
	if err := ObserveSessionChat(s, "chat-A", "session-A", *now); err != nil {
		t.Fatal(err)
	}
	id := s.data.Inbox[0].ID
	if ReadyInvitation(s) != nil {
		t.Fatal("pending grant")
	}
	if v, err := ConsumeInvitation(s, id); v != nil || err != nil {
		t.Fatal("consumed pending invitation")
	}
	request(t, s, "POST", "/respond", map[string]string{"id": id, "answer": "accept"}, 200)
	v := ReadyInvitation(s)
	if v == nil || v.ID != id || v.SessionID != "session-A" || v.Source != "chat-A" ||
		v.ExpiresAt != now.Add(inviteLifetime) {
		t.Fatalf("accepted grant: %+v", v)
	}
	return s, id
}

func TestConsumeOnceAcrossClientsAndRestart(t *testing.T) {
	now := noon
	dir := t.TempDir()
	s, id := accepted(t, &now, dir)
	if v, err := ConsumeInvitation(s, ""); v != nil || err != nil {
		t.Fatal("empty ID consumed")
	}
	path := s.path
	s.path = filepath.Join(dir, "missing", "state.json")
	if v, err := ConsumeInvitation(s, id); v != nil || err == nil || ReadyInvitation(s) == nil {
		t.Fatal("failed save granted or charged")
	}
	s.path = path
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			v, err := ConsumeInvitation(s, id)
			if err != nil {
				t.Error(err)
			}
			if v != nil {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || !CallAllowed(s, id) || ReadyInvitation(s) != nil {
		t.Fatal("double use or double billing")
	}
	now = now.Add(time.Hour)
	if !CallAllowed(s, id) {
		t.Fatal("admission deadline interrupted active call")
	}
	reopened := openTest(t, dir, &now)
	if v, err := ConsumeInvitation(reopened, id); v != nil || err != nil || len(reopened.data.Usage) != 1 {
		t.Fatal("restart reused grant")
	}
	request(t, reopened, "DELETE", "/", nil, 200)
	if CallAllowed(reopened, id) {
		t.Fatal("clear did not revoke")
	}
}

func TestExpiredOrRevokedAcceptedInvitation(t *testing.T) {
	for _, stage := range []string{"accepted", "active"} {
		for _, reason := range []string{"expire", "disable", "zero", "pause", "mode", "dnd", "quiet", "remove", "optout"} {
			if stage == "active" && reason == "expire" {
				continue
			}
			t.Run(stage+"/"+reason, func(t *testing.T) {
				now := noon
				s, id := accepted(t, &now, t.TempDir())
				if stage == "active" {
					if v, err := ConsumeInvitation(s, id); v == nil || err != nil {
						t.Fatal(err)
					}
				}
				old := s.data.Preferences
				p := old
				switch reason {
				case "expire":
					now = now.Add(inviteLifetime)
					s.tick()
				case "disable":
					p.Enabled = false
				case "zero":
					p.DailyLimit = 0
				case "pause":
					p.Mode = "paused"
				case "mode":
					p.Mode = "romantic"
				case "dnd":
					p.DND = true
				case "quiet":
					p.QuietFrom = "11:00"
					p.QuietTo = "13:00"
				case "remove":
					request(t, s, "POST", "/cancel", map[string]string{"id": id}, 200)
				case "optout":
					p.Invitations = false
				}
				request(t, s, "PUT", "/preferences", p, 200)
				request(t, s, "PUT", "/preferences", old, 200)
				if ReadyInvitation(s) != nil || CallAllowed(s, id) {
					t.Fatal("revived stale permission")
				}
				if v, err := ConsumeInvitation(s, id); v != nil || err != nil {
					t.Fatal("revoked grant consumed")
				}
			})
		}
	}
}
