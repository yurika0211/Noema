package eventlog

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
)

func TestRunIDsBeforeFirstFrameAndAfterRestart(t *testing.T) {
	dir := t.TempDir()
	log, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	const session = "ctx_abcdefghijklmnopqrstuvwxyz"
	const message = "synthetic-private-message"
	const n = 32
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, replay, err := log.BeginRun("local", session, fmt.Sprintf("private-client-%02d", i), message)
			if err != nil || replay {
				t.Errorf("begin: replay=%v err=%v", replay, err)
			}
			ids[i] = id
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	valid := regexp.MustCompile("^[A-Za-z0-9_:.~-]{1,128}$")
	check := func(id string) {
		t.Helper()
		if !valid.MatchString(id) || !strings.HasPrefix(id, "run_"+session+"_") || strings.Contains(id, "private") || seen[id] {
			t.Fatalf("duplicate, unbound or invalid run ID %q before first frame", id)
		}
		seen[id] = true
	}
	for _, id := range ids {
		check(id)
	}
	for range n {
		id, replay, err := log.BeginRun("local", session, "", message)
		if err != nil || replay {
			t.Fatalf("no request key: %v %v", replay, err)
		}
		check(id)
	}
	if log.LastSeq(session) != 0 {
		t.Fatal("begin advanced replay cursor")
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	// Old decimal suffixes must replay unchanged alongside newly minted IDs.
	legacy := "run_" + session + "_1"
	b, err := json.Marshal(record{Kind: recordRun, Run: &runRecord{Key: "local/legacy", InputHash: hashInput(message), RunID: legacy, Status: "running"}})
	if err != nil {
		t.Fatal(err)
	}
	appendRaw(t, sessionFile(t, dir), string(b)+"\n")
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	verify := func(key, want string) {
		t.Helper()
		id, replay, err := reopened.BeginRun("local", session, key, message)
		if err != nil || !replay || id != want {
			t.Fatalf("unstable run %q: %s %v %v", key, id, replay, err)
		}
	}
	verify("legacy", legacy)
	for i, id := range ids {
		verify(fmt.Sprintf("private-client-%02d", i), id)
	}
}
