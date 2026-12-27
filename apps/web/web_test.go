package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Run through the repository's existing Go job. Pure Go builds can still
// run the protocol tests without a local Node or Python installation.
func runCheck(t *testing.T, name string, args ...string) {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(err)
		}
		t.Skipf("%s not installed", name)
	}
	cmd := exec.Command(path, args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, output)
	}
}
func TestGeneratedTheme(t *testing.T) {
	runCheck(t, "python3", "../../scripts/tokens.py", "--check")
}
func TestWebClients(t *testing.T) {
	scripts, err := filepath.Glob("*_test.js")
	if err != nil || len(scripts) == 0 {
		t.Fatalf("missing web tests: %v", err)
	}
	runCheck(t, "node", append([]string{"--test"}, scripts...)...)
}
