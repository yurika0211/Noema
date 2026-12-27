package activity

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
)

func TestActivityWebScriptAgainstHTTP(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js unavailable")
	}
	h, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	api := http.StripPrefix("/v1/activity", h)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer activity-test-only" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		api.ServeHTTP(w, r)
	}))
	defer server.Close()
	cmd := exec.Command(node, "../../apps/web/activity_test.js", server.URL)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	t.Log(string(out))
}
