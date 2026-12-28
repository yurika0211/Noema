package transport

import (
	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/estuary"
	"github.com/yurika0211/Noema/internal/protocol"
	"strings"
	"testing"
)

func TestContextRechecksProjectionAndConsent(t *testing.T) {
	ledger, err := estuary.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	mode := "friend"
	srv := &Server{Engine: &stubEngine{caps: engine.Capabilities{HostContext: true, ControlledMemory: true}}, Ledger: ledger, Relationship: func() string { return mode }}
	add := func(id, text, claim string, fiction bool) protocol.MemoryRef {
		_, err := estuary.AppendChatTurn(ledger, estuary.ChatTurnInput{Envelope: protocol.Envelope{EventID: id, SessionID: "s"}, UserMessage: text, AssistantText: "other speaker", Fictional: fiction})
		if err != nil {
			t.Fatal(err)
		}
		p := estuary.Projection{SubjectID: "user", EventID: id, Revision: 1, Claim: claim}
		if claim == "inference" {
			p.Text = "derived"
		}
		r, err := ledger.ProjectMemory(p)
		if err != nil {
			t.Fatal(err)
		}
		return protocol.MemoryRef{SubjectID: "user", EventID: r.EventID, Revision: r.Revision, ConsentGeneration: r.ConsentGeneration}
	}
	ref := add("one", "quoted fact", "fact", false)
	host, err := srv.hostContext("", []protocol.MemoryRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []protocol.MemoryRef{
		add("two", "fiction", "fact", true), add("three", "inferred", "inference", false), add("four", strings.Repeat("x", engine.ContextBudget), "fact", false),
		{SubjectID: "character", EventID: ref.EventID, Revision: 1, ConsentGeneration: 1},
		{SubjectID: "user", EventID: "one", Revision: 1, ConsentGeneration: 1},
		{SubjectID: "user", EventID: ref.EventID, Revision: 2, ConsentGeneration: 1},
		{SubjectID: "user", EventID: ref.EventID, Revision: 1, ConsentGeneration: 2},
	} {
		if _, err := srv.hostContext("", []protocol.MemoryRef{bad}); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if _, err := srv.hostContext("fictional_scene", []protocol.MemoryRef{ref}); err == nil {
		t.Fatal("fictional scene used private evidence")
	}
	if _, err := srv.hostContext("unknown", nil); err == nil {
		t.Fatal("accepted unknown domain")
	}
	mode = "paused"
	if _, err = host.Resolve(); err == nil {
		t.Fatal("sent while paused")
	}
	mode = "romantic"
	snap, err := host.Resolve()
	if err != nil || snap.Relationship != mode || len(snap.Facts) != 1 || snap.Facts[0].Text != "quoted fact" || snap.Facts[0].Source != "one" {
		t.Fatal(snap, err)
	}
	if _, err := ledger.Revise(estuary.RevisionRequest{SubjectID: "user", Namespace: "event", EventID: "one", Revision: 1, Action: "delete"}); err != nil {
		t.Fatal(err)
	}
	if _, err = host.Resolve(); err == nil {
		t.Fatal("stale context reused after deletion")
	}
	srv.Engine = &stubEngine{}
	if _, err = srv.hostContext("", []protocol.MemoryRef{ref}); err == nil {
		t.Fatal("sdk accepted memory")
	}
}
