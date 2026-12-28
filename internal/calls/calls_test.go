package calls

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yurika0211/Noema/internal/decisions"
)

// Each client uses a separate TCP connection pool, like a browser and a
// native client controlling the same local owner. Launcher tests cover auth.
type rig struct {
	t            *testing.T
	url, id, dir string
	a, b         *http.Client
	cancel       context.CancelFunc
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	dir := t.TempDir()
	d, err := decisions.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	m.Handle("/decisions/", http.StripPrefix("/decisions", d))
	m.Handle("/calls/", http.StripPrefix("/calls", Open(ctx, d)))
	srv := httptest.NewServer(m)
	newClient := func() *http.Client { return &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second} }
	x := &rig{t: t, url: srv.URL, dir: dir, a: newClient(), b: newClient(), cancel: cancel}
	t.Cleanup(func() { cancel(); x.a.CloseIdleConnections(); x.b.CloseIdleConnections(); srv.Close() })
	x.request(x.a, "PUT", "/decisions/preferences", `{"mode":"friend","time_zone":"UTC","daily_limit":1,"enabled":true,"invitations":true}`, 200, nil)
	if err := decisions.ObserveSessionChat(d, "event-A", "session-A", time.Now()); err != nil {
		t.Fatal(err)
	}
	var inbox struct {
		Inbox []struct {
			ID string `json:"id"`
		} `json:"inbox"`
	}
	x.request(x.b, "GET", "/decisions/", "", 200, &inbox)
	if len(inbox.Inbox) != 1 {
		t.Fatal("invitation missing")
	}
	x.id = inbox.Inbox[0].ID
	return x
}

func (x *rig) request(client *http.Client, method, path, body string, status int, out any) {
	x.t.Helper()
	req, err := http.NewRequest(method, x.url+path, strings.NewReader(body))
	if err != nil {
		x.t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != status || res.Header.Get("Cache-Control") != "no-store" {
		x.t.Fatalf("%s %s: status %d want %d", method, path, res.StatusCode, status)
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			x.t.Fatal(err)
		}
	}
}

func (x *rig) accept() {
	x.t.Helper()
	x.request(x.a, "POST", "/decisions/respond", fmt.Sprintf(`{"id":%q,"answer":"accept"}`, x.id), 200, nil)
}

func (x *rig) state() view {
	x.t.Helper()
	var v view
	x.request(x.b, "GET", "/calls/", "", 200, &v)
	return v
}

func (x *rig) post(path, body string, status int) view {
	x.t.Helper()
	var v view
	var out any
	if status == 200 {
		out = &v
	}
	x.request(x.b, "POST", "/calls/"+path, body, status, out)
	return v
}
func (x *rig) start(seconds int) string {
	x.t.Helper()
	x.accept()
	return x.post("start", fmt.Sprintf(`{"invitation_id":%q,"seconds":%d}`, x.id, seconds), 200).CallID
}

type stream struct {
	t    *testing.T
	dec  *json.Decoder
	body io.ReadCloser
}

func (x *rig) stream(id, phrase string, turn int, local bool) *stream {
	x.t.Helper()
	body := fmt.Sprintf(`{"call_id":%q,"turn":%d,"phrase":%q,"local_voice":%t}`, id, turn, phrase, local)
	res, err := x.a.Post(x.url+"/calls/turn", "application/json", strings.NewReader(body))
	if err != nil {
		x.t.Fatal(err)
	}
	x.t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/x-ndjson" {
		x.t.Fatalf("turn: %s", res.Status)
	}
	s := &stream{x.t, json.NewDecoder(res.Body), res.Body}
	s.next("recognizing")
	return s
}

func (s *stream) next(kind string) frame {
	s.t.Helper()
	var f frame
	if err := s.dec.Decode(&f); err != nil || f.Type != kind {
		s.t.Fatalf("want %s: %+v %v", kind, f, err)
	}
	return f
}
func (s *stream) terminal(kind, reason string) {
	s.t.Helper()
	if f := s.next(kind); f.Reason != reason || f.Text != "" {
		s.t.Fatalf("unexpected terminal: %+v", f)
	}
	if err := s.dec.Decode(new(frame)); err != io.EOF {
		s.t.Fatalf("stream not closed: %v", err)
	}
	s.body.Close()
}

func TestCrossDeviceControl(t *testing.T) {
	x := newRig(t)
	start := fmt.Sprintf(`{"invitation_id":%q,"seconds":30}`, x.id)
	x.post("start", start, 409)
	x.accept()
	if v := x.state(); v.State != "idle" || v.Invitation == nil || v.Invitation.Source != "event-A" {
		t.Fatal(v)
	}
	v := x.post("start", start, 200)
	if v.SessionID != "session-A" || v.Source != "event-A" || v.State != "listening" || v.CallID == "" || v.RemainingMS <= 0 {
		t.Fatal(v)
	}
	x.post("start", start, 409)
	id := v.CallID
	s := x.stream(id, "hello", 1, true)
	if f := s.next("recognized"); f.Text != "你好。" || f.Turn != 1 {
		t.Fatal(f)
	}
	if f := s.next("speech"); f.Text == "" {
		t.Fatal(f)
	}
	if v = x.state(); v.State != "speaking" || v.Turn != 1 {
		t.Fatal(v)
	}
	x.post("turn", fmt.Sprintf(`{"call_id":%q,"turn":2,"phrase":"hello"}`, id), 409)
	x.post("interrupt", `{"call_id":"other","turn":1}`, 409)
	prev := fmt.Sprintf(`{"call_id":%q,"turn":1}`, id)
	v = x.post("interrupt", prev, 200)
	if v.State != "listening" || v.Turn != 1 {
		t.Fatal(v)
	}
	s.terminal("interrupted", "")
	x.post("turn", fmt.Sprintf(`{"call_id":%q,"turn":1,"phrase":"hello"}`, id), 409)
	s = x.stream(id, "continue", 2, true)
	s.next("recognized")
	s.next("speech")
	x.post("interrupt", prev, 409)
	x.post("playback", fmt.Sprintf(`{"call_id":%q,"turn":1,"result":"done"}`, id), 409)
	x.post("playback", fmt.Sprintf(`{"call_id":%q,"turn":2,"result":"done"}`, id), 200)
	s.terminal("done", "")
	s = x.stream(id, "hello", 3, true)
	s.next("recognized")
	s.next("speech")
	x.post("hangup", `{"call_id":"other"}`, 409)
	v = x.post("hangup", fmt.Sprintf(`{"call_id":%q}`, id), 200)
	s.terminal("ended", "hung_up")
	if v.State != "ended" || v.SessionID != "" || v.CallID != "" || v.Source != "" || v.Turn != 3 {
		t.Fatal(v)
	}
	x.post("start", start, 409)
	x.request(x.a, "DELETE", "/calls/", "", 200, &v)
	if v.State != "idle" || v.Turn != 0 {
		t.Fatal(v)
	}
	x.post("start", start, 409)
	data, err := os.ReadFile(filepath.Join(x.dir, "decisions", "state.json"))
	if err != nil || bytes.Contains(data, []byte(id)) || bytes.Contains(data, []byte("听得到")) || bytes.Contains(data, []byte("你好")) {
		t.Fatal("call content persisted")
	}
}

func TestStopWhilePlaying(t *testing.T) {
	for _, reason := range []string{"revoked", "hung_up", "time_limit", "shutdown", "tts_failed"} {
		t.Run(reason, func(t *testing.T) {
			x := newRig(t)
			budget := 30
			if reason == "time_limit" {
				budget = 1
			}
			id := x.start(budget)
			s := x.stream(id, "hello", 1, true)
			s.next("recognized")
			s.next("speech")
			switch reason {
			case "revoked":
				x.request(x.b, "DELETE", "/decisions/", "", 200, nil)
			case "hung_up":
				x.request(x.b, "DELETE", "/calls/", "", 409, nil)
				if v := x.state(); v.CallID != id || v.State != "speaking" {
					t.Fatal("stale clear ended new call", v)
				}
				x.post("hangup", fmt.Sprintf(`{"call_id":%q}`, id), 200)
			case "shutdown":
				x.cancel()
			case "tts_failed":
				x.post("playback", fmt.Sprintf(`{"call_id":%q,"turn":1,"result":"failed"}`, id), 200)
			}
			s.terminal("ended", reason)
			v := x.state()
			if v.CallID != "" || v.Source != "" || v.Reason != reason {
				t.Fatal(v)
			}
		})
	}
}

func TestCaptionAndFallback(t *testing.T) {
	x := newRig(t)
	id := x.start(30)
	s := x.stream(id, "continue", 1, false)
	s.next("recognized")
	s.next("speech")
	x.post("playback", fmt.Sprintf(`{"call_id":%q,"turn":1,"result":"done"}`, id), 409)
	s.terminal("done", "")
	s = x.stream(id, "unclear", 2, false)
	s.terminal("ended", "asr_failed")
	if v := x.state(); v.Reason != "asr_failed" || v.State != "ended" {
		t.Fatal(v)
	}
}

func TestDisconnectCancelsPlayback(t *testing.T) {
	x := newRig(t)
	id := x.start(30)
	s := x.stream(id, "hello", 1, true)
	s.next("recognized")
	s.next("speech")
	s.body.Close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		v := x.state()
		if v.Reason == "disconnected" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("still active: %+v", v)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBoundedAndSingleAdmission(t *testing.T) {
	x := newRig(t)
	x.accept()
	x.request(x.a, "GET", "/calls/?key=bad", "", 400, nil)
	for _, body := range []string{`{}`, `{"invitation_id":"no","seconds":301}`, `{"invitation_id":"no","seconds":0}`, `{"id":"x"}`, `{}{}`, strings.Repeat(" ", 1200) + "{}"} {
		x.post("start", body, 400)
	}
	start := fmt.Sprintf(`{"invitation_id":%q,"seconds":30}`, x.id)
	var success atomic.Int32
	done := make(chan struct{}, 2)
	for _, client := range []*http.Client{x.a, x.b} {
		go func() {
			defer func() { done <- struct{}{} }()
			res, err := client.Post(x.url+"/calls/start", "application/json", strings.NewReader(start))
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			if res.StatusCode == 200 {
				success.Add(1)
			} else if res.StatusCode != 409 {
				t.Error(res.Status)
			}
		}()
	}
	<-done
	<-done
	if success.Load() != 1 {
		t.Fatal("concurrent admission")
	}
	id := x.state().CallID
	for _, tail := range []string{`"phrase":"not-a-sample"`, `"audio":"private"`, `"phrase":"hello","session_id":"other"`, `"phrase":"hello","text":"private"`} {
		x.post("turn", fmt.Sprintf(`{"call_id":%q,"turn":1,%s}`, id, tail), 400)
	}
	for i := 1; i <= maxTurns; i++ {
		s := x.stream(id, "continue", i, true)
		x.post("interrupt", fmt.Sprintf(`{"call_id":%q,"turn":%d}`, id, i), 200)
		s.terminal("interrupted", "")
	}
	if v := x.state(); v.Reason != "turn_limit" || v.Turn != maxTurns {
		t.Fatal(v)
	}
}
