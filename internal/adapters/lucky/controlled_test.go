package lucky

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yurika0211/Noema/internal/engine"
)

func testControlled(t *testing.T, h http.HandlerFunc) *Controlled {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	a, err := OpenControlled(Config{Provider: "openai", HomeDir: t.TempDir(), APIBase: s.URL + "/v1", APIKey: "synthetic", Model: "fake", SystemPrompt: "static persona"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}
func TestControlledLiveLoop(t *testing.T) {
	var count atomic.Int32
	a := testControlled(t, func(w http.ResponseWriter, r *http.Request) {
		var c completion
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer synthetic" || json.NewDecoder(r.Body).Decode(&c) != nil || !c.Stream || len(c.Messages) != 4 {
			t.Error("incorrect model request")
			w.WriteHeader(400)
			return
		}
		n := count.Add(1)
		quoted := strings.Contains(c.Messages[2].Content, "selected-value")
		if c.Messages[0].Content != "static persona" || c.Messages[2].Role != "system" || quoted != (n == 1) || c.Messages[3] != (message{"user", fmt.Sprint("question-", n)}) {
			t.Errorf("invalid turn %d %+v", n, c)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\ndata: [DONE]\n\n")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id, err := a.NewSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.agent.ContextMemory() != nil {
		t.Fatal("unexpected native memory")
	}
	host := &engine.HostContext{Resolve: func() (engine.Snapshot, error) {
		return engine.Snapshot{Version: engine.ContextVersion, Source: "noema.preferences", BudgetBytes: engine.ContextBudget, Relationship: "friend", Facts: []engine.Fact{{Subject: "user", Source: "evt-x", Version: 1, Domain: "real_interaction", Text: "selected-value"}}}, nil
	}}
	for turn := 1; turn <= 2; turn++ {
		ch, err := a.StartTurn(ctx, engine.RunRequest{SessionID: id, Message: fmt.Sprint("question-", turn), HostContext: host})
		if err != nil {
			t.Fatal(err)
		}
		host = nil
		var done, content bool
		for e := range ch {
			if e.Err != nil {
				t.Fatalf("turn %d after %d provider calls: %v", turn, count.Load(), e.Err)
			}
			content = content || e.Type == engine.EventContent
			done = done || e.Type == engine.EventDone
		}
		if !done || !content || count.Load() != int32(turn) {
			t.Fatalf("turn %d done=%v content=%v requests=%d", turn, done, content, count.Load())
		}
	}
	err = filepath.WalkDir(a.home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), "selected-value") || strings.Contains(string(b), "synthetic") {
			t.Errorf("sensitive context on disk: %s", d.Name())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.EraseSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.StartTurn(ctx, engine.RunRequest{SessionID: id, Message: "after"}); err == nil {
		t.Fatal("deleted session survived")
	}
}

func TestControlledRejectsUnsafeEndpoints(t *testing.T) {
	for _, base := range []string{"", "http://example.org/v1", "http://127.0.0.1.example/v1", "https://a:b@localhost", "https://example.org/?token=x", "https://example.org/#x"} {
		a, err := OpenControlled(Config{Provider: "openai", HomeDir: t.TempDir(), Model: "fake", APIBase: base, SystemPrompt: "test"})
		if err == nil {
			a.Close()
			t.Fatalf("accepted %q", base)
		}
	}
}
func TestControlledWireErrors(t *testing.T) {
	var reached atomic.Bool
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Store(true) }))
	defer dst.Close()
	a := testControlled(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dst.URL, http.StatusTemporaryRedirect)
	})
	ctx := context.WithValue(context.Background(), turnKey{}, engine.RunRequest{Message: "hello"})
	if _, err := a.provider.ChatStream(ctx, nil); err == nil || reached.Load() {
		t.Fatal("followed redirect")
	}
	if _, err := a.provider.ChatStream(context.Background(), nil); err == nil {
		t.Fatal("sent auxiliary request")
	}
}
