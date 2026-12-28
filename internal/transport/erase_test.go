package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/estuary"
	"github.com/yurika0211/Noema/internal/eventlog"
	"github.com/yurika0211/Noema/internal/protocol"
	"github.com/yurika0211/Noema/internal/revocation"
)

type eraseEngine struct {
	*stubEngine
	fail   bool
	erased []string
	home   string
}

func (e *eraseEngine) HomeDir() string                { return e.home }
func (e *eraseEngine) CanEraseSession(id string) bool { return strings.HasPrefix(id, "test_") }
func (e *eraseEngine) EraseSession(_ context.Context, id string) error {
	if e.fail {
		return errors.New("sensitive internal detail")
	}
	e.erased = append(e.erased, id)
	return nil
}

func eraseServer(t *testing.T, dir string, eng engine.Engine) (*Server, func()) {
	t.Helper()
	l, err := estuary.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := estuary.OpenIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.AttachIndex(idx); err != nil {
		t.Fatal(err)
	}
	store, err := eventlog.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Engine: eng, Log: store, Ledger: l, APIKey: "synthetic"}
	return s, func() { _ = store.Close(); _ = l.Close(); _ = idx.Close() }
}

const eraseID = "test_private"

func seedErase(t *testing.T, s *Server, id, secret string) string {
	t.Helper()
	if _, _, err := s.Log.BeginRun("local", id, "rk", secret); err != nil {
		t.Fatal(err)
	}
	env, err := s.Log.Append(id, protocol.Envelope{Type: protocol.TypeDone, ClientRequestID: "rk", Payload: eventlog.MustPayload(protocol.ContentPayload{Text: secret})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = estuary.AppendChatTurn(s.Ledger, estuary.ChatTurnInput{Envelope: env, UserMessage: secret, AssistantText: secret}); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{estuary.SubjectUser, estuary.SubjectCharacter} {
		if _, err = s.Ledger.ProjectMemory(estuary.Projection{SubjectID: sub, EventID: env.EventID, Revision: 1, Claim: estuary.Fact}); err != nil {
			t.Fatal(err)
		}
	}
	return env.EventID
}

func erasePost(t *testing.T, h http.Handler, action string, q eraseRequest, want int) string {
	t.Helper()
	b, _ := json.Marshal(q)
	req := httptest.NewRequest("POST", "/v1/inspector/erase/"+action, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer synthetic")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "sensitive") {
		t.Fatalf("%s: got %d %q want %d", action, w.Code, w.Body.String(), want)
	}
	var resp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if action == "preview" && want == 200 && resp.Token == "" {
		t.Fatal("empty confirmation token")
	}
	return resp.Token
}

func verifyRevoked(t *testing.T, s *Server, secret string) {
	t.Helper()
	if _, _, err := s.Log.Snapshot(eraseID, 0); !errors.Is(err, revocation.ErrRevoked) {
		t.Fatalf("snapshot: %v", err)
	}
	if len(s.Log.ForRequest(eraseID, "rk")) != 0 {
		t.Fatal("replay still available")
	}
	if _, err := s.Log.Append(eraseID, protocol.Envelope{}); !errors.Is(err, revocation.ErrRevoked) {
		t.Fatalf("append: %v", err)
	}
	for _, key := range []string{"", "rk"} {
		if _, _, err := s.Log.BeginRun("local", eraseID, key, secret); !errors.Is(err, revocation.ErrRevoked) {
			t.Fatalf("begin run: %v", err)
		}
	}
	if _, err := eventlog.AcquireSession(s.Log.Dir(), eraseID); !errors.Is(err, revocation.ErrRevoked) {
		t.Fatalf("CLI: %v", err)
	}
	if _, err := s.Ledger.Append(estuary.Record{SubjectID: estuary.SubjectUser, Namespace: estuary.NamespaceEvent, SessionID: eraseID, EventID: "late"}); !errors.Is(err, revocation.ErrRevoked) {
		t.Fatalf("late record: %v", err)
	}
	for _, subject := range []string{estuary.SubjectUser, estuary.SubjectCharacter} {
		hits, err := s.Ledger.Search(context.Background(), subject, secret)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hits {
			if h.Content == secret {
				t.Fatal("stale index")
			}
		}
		for _, ns := range []string{estuary.NamespaceEvent, estuary.NamespaceMemory} {
			rows, err := s.Ledger.List(estuary.Filter{SubjectID: subject, Namespace: ns, Status: "all"})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 || rows[0].Status != estuary.Deleted || rows[0].Payload != nil || rows[0].ConsentGeneration != 2 || rows[1].Status != estuary.Active {
				t.Fatalf("rows: %+v", rows)
			}
		}
	}
	raw, err := os.ReadFile(s.Ledger.Path())
	if err != nil || bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("stale ledger %v", err)
	}
	if _, err = os.Stat(filepath.Join(s.Log.Dir(), "sessions", eraseID+".jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale protocol log: %v", err)
	}
}

func TestEraseConfirmationAndRecovery(t *testing.T) {
	dir := t.TempDir()
	eng := &eraseEngine{stubEngine: &stubEngine{sessionID: eraseID}, fail: true, home: "A"}
	s, closeServer := eraseServer(t, dir, eng)
	h := s.withAuth(s.routes())
	secret := "synthetic-private-phrase"
	seedErase(t, s, eraseID, secret)
	seedErase(t, s, "test_other", "preserve")
	q := eraseRequest{Session: eraseID}
	erasePost(t, h, "confirm", q, 409)
	erasePost(t, h, "preview", eraseRequest{Session: "../test_1"}, 400)
	erasePost(t, h, "preview", eraseRequest{Session: "foreign"}, 422)
	erasePost(t, h, "preview", eraseRequest{Session: "test_unknown"}, 404)
	confirm := func() eraseRequest {
		return eraseRequest{Session: eraseID, Token: erasePost(t, h, "preview", q, 200), Confirm: eraseID}
	}
	wrong := confirm()
	wrong.Confirm = "test_other"
	erasePost(t, h, "confirm", wrong, 409)
	stale := confirm()
	if _, err := s.Log.Append(eraseID, protocol.Envelope{Type: protocol.TypeContent}); err != nil {
		t.Fatal(err)
	}
	erasePost(t, h, "confirm", stale, 409)
	release, err := s.Log.AcquireSession(eraseID)
	if err != nil {
		t.Fatal(err)
	}
	erasePost(t, h, "preview", q, 409)
	release()
	locked := confirm()
	release, err = eventlog.AcquireSession(dir, eraseID)
	if err != nil {
		t.Fatal(err)
	}
	erasePost(t, h, "confirm", locked, 409)
	release()
	if len(s.Log.After(eraseID, 0)) != 2 {
		t.Fatal("failed confirmations changed data")
	}
	attempt := confirm()
	erasePost(t, h, "confirm", attempt, 503)
	erasePost(t, h, "confirm", attempt, 409)
	verifyRevoked(t, s, secret)
	closeServer()

	// The other adapter/home must not receive a pending deletion.
	eng.fail = false
	eng.home = "B"
	s, closeServer = eraseServer(t, dir, eng)
	h = s.withAuth(s.routes())
	erasePost(t, h, "preview", q, 422)
	if len(eng.erased) != 0 {
		t.Fatal("wrong home erased")
	}
	verifyRevoked(t, s, secret)
	closeServer()
	eng.home = "A"
	s, closeServer = eraseServer(t, dir, eng)
	defer closeServer()
	h = s.withAuth(s.routes())
	if len(eng.erased) != 1 || eng.erased[0] != eraseID {
		t.Fatalf("restart did not resume: %v", eng.erased)
	}
	verifyRevoked(t, s, secret)
	erasePost(t, h, "preview", q, 410)
	audit, err := os.ReadFile(filepath.Join(dir, "revocations", revocation.Digest(eraseID)+".json"))
	if err != nil || bytes.Contains(audit, []byte(eraseID)) || !bytes.Contains(audit, []byte("completed_at")) {
		t.Fatalf("audit: %s %v", audit, err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	conn := dialWS(t, strings.TrimPrefix(server.URL, "http://"), "synthetic", eraseID)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var reply protocol.Envelope
	if err := conn.ReadJSON(&reply); err != nil || reply.Type != protocol.TypeError || !strings.Contains(string(reply.Payload), "session revoked") {
		t.Fatalf("reconnect: %+v %v", reply, err)
	}
	if eng.starts.Load() != 0 {
		t.Fatal("unexpected model turn")
	}
}

func TestEraseAuthorizationAndSingleEvent(t *testing.T) {
	eng := &eraseEngine{stubEngine: &stubEngine{}}
	s, closeServer := eraseServer(t, t.TempDir(), eng)
	defer closeServer()
	event := seedErase(t, s, eraseID, "event")
	h := s.withAuth(s.routes())
	for _, path := range []string{"preview", "confirm"} {
		r := httptest.NewRequest("POST", "/v1/inspector/erase/"+path+"?access_token=synthetic", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatal(w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/v1/inspector/erase/preview", io.NopCloser(strings.NewReader("{}")))
	r.Header.Set("Authorization", "Bearer synthetic")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 415 {
		t.Fatal(w.Code)
	}
	for i, action := range []string{"correct", "delete"} {
		q := estuary.RevisionRequest{SubjectID: estuary.SubjectUser, Namespace: estuary.NamespaceEvent, EventID: event, Revision: uint64(i + 1), Action: action}
		if i == 0 {
			q.Text = "correction"
		}
		if _, err := s.Ledger.Revise(q); err != nil {
			t.Fatal(err)
		}
	}
	if len(eng.erased) != 0 || len(s.Log.After(eraseID, 0)) != 1 {
		t.Fatal("single event escalated to session deletion")
	}
}

func TestEraseRestoredFilesRemainBlockedWithJournal(t *testing.T) {
	dir := t.TempDir()
	eng := &eraseEngine{stubEngine: &stubEngine{}}
	s, closeServer := eraseServer(t, dir, eng)
	seedErase(t, s, eraseID, "from-backup")
	ledgerPath, logPath := s.Ledger.Path(), filepath.Join(dir, "sessions", eraseID+".jsonl")
	oldLedger, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	oldLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	h := s.withAuth(s.routes())
	q := eraseRequest{Session: eraseID}
	q.Token = erasePost(t, h, "preview", q, 200)
	q.Confirm = eraseID
	erasePost(t, h, "confirm", q, 200)
	closeServer()
	for path, data := range map[string][]byte{ledgerPath: oldLedger, logPath: oldLog} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, closeServer = eraseServer(t, dir, eng)
	defer closeServer()
	if _, _, err := s.Log.Snapshot(eraseID, 0); !errors.Is(err, revocation.ErrRevoked) {
		t.Fatal(err)
	}
	for _, subject := range []string{estuary.SubjectUser, estuary.SubjectCharacter} {
		for _, ns := range []string{estuary.NamespaceEvent, estuary.NamespaceMemory} {
			rows, err := s.Ledger.List(estuary.Filter{SubjectID: subject, Namespace: ns, Status: "all"})
			if err != nil || len(rows) != 1 || rows[0].Status != estuary.Deleted || rows[0].Payload != nil {
				t.Fatal("old ledger restored active data")
			}
		}
	}
	_ = s.routes()
	if len(eng.erased) != 1 {
		t.Fatal("completed operation replayed against another engine snapshot")
	}
}
