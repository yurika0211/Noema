package lucky

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yurika0211/Noema/internal/engine"
)

func TestEraseUsesSDKAndGuardsScope(t *testing.T) {
	cfg := Config{HomeDir: t.TempDir(), Provider: "openai", Model: "gpt-test", APIKey: "unused"}
	a, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ctx := context.Background()
	id, err := a.NewSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.agent.RenameSession(id, "synthetic-title"); err != nil {
		t.Fatal(err)
	}
	if _, err = a.agent.GetSession(id); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(cfg.HomeDir, "sessions")
	if _, err = os.Stat(filepath.Join(root, id+".meta.json")); err != nil {
		t.Fatal(err)
	}
	other, err := a.NewSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "../" + id, "ctx_123", " " + id, id + "/.."} {
		if err = a.EraseSession(ctx, bad); !errors.Is(err, engine.ErrUnsupported) {
			t.Fatalf("%q: %v", bad, err)
		}
	}
	if err := a.CheckSessionErasure(id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = a.EraseSession(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.CheckSessionErasure(id); !errors.Is(err, engine.ErrUnsupported) {
		t.Fatal(err)
	}
	if _, err = a.agent.GetSession(id); err == nil {
		t.Fatal("SDK still holds session")
	}
	if _, err = a.agent.GetSession(other); err != nil {
		t.Fatal(err)
	}
	if err = a.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, err = reopened.agent.GetSession(id); err == nil {
		t.Fatal("recreated after restart")
	}
	if err = os.MkdirAll(filepath.Join(root, id), 0700); err != nil {
		t.Fatal(err)
	}
	if err = reopened.EraseSession(ctx, id); err == nil {
		t.Fatal("unmanaged transcript should stay pending")
	}
}
