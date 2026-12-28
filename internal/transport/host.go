package transport

import (
	"encoding/json"
	"errors"

	"github.com/yurika0211/Noema/internal/engine"
	"github.com/yurika0211/Noema/internal/protocol"
)

var errSelection = errors.New("selected memory unavailable, expired or revoked")

// Only opaque references cross the chat boundary. Re-resolve on every model
// invocation, including a retry after the runtime rebuilds the context.
func (s *Server) hostContext(domain string, refs []protocol.MemoryRef) (*engine.HostContext, error) {
	switch domain {
	case "", "real_interaction":
	case "fictional_scene":
		if len(refs) > 0 {
			return nil, errSelection
		}
	default:
		return nil, engine.ErrInvalidRequest
	}
	caps := s.Engine.Capabilities()
	if !caps.HostContext || !caps.ControlledMemory {
		if len(refs) != 0 {
			return nil, engine.Unsupported("controlled_memory")
		}
		return nil, nil
	}
	if len(refs) > 4 {
		return nil, errSelection
	}
	resolve := func() (engine.Snapshot, error) {
		snap := engine.Snapshot{Domain: domain, Version: engine.ContextVersion, Relationship: "unspecified", Source: "noema.preferences", BudgetBytes: engine.ContextBudget}
		if s.Relationship != nil {
			switch mode := s.Relationship(); mode {
			case "friend", "romantic", "paused":
				snap.Relationship = mode
			}
		}
		seen := map[string]bool{}
		for _, ref := range refs {
			if s.Ledger == nil || snap.Relationship == "paused" || seen[ref.EventID] {
				return engine.Snapshot{}, errSelection
			}
			seen[ref.EventID] = true
			r, err := s.Ledger.SelectedMemory(ref.SubjectID, ref.EventID, ref.Revision, ref.ConsentGeneration)
			if err != nil {
				return engine.Snapshot{}, errSelection
			}
			text, _ := r.Payload["text"].(string)
			snap.Facts = append(snap.Facts, engine.Fact{Subject: r.SubjectID, Source: r.Provenance.SourceID, Version: r.Provenance.Version, Domain: r.Provenance.Domain, Text: text})
		}
		if _, err := snap.Encode(); err != nil {
			return engine.Snapshot{}, err
		}
		return snap, nil
	}
	if _, err := resolve(); err != nil {
		return nil, err
	}
	return &engine.HostContext{Resolve: resolve}, nil
}

func inputIdentity(body protocol.ChatPayload) string {
	if len(body.Memory) == 0 && body.Domain == "" {
		return body.Message
	}
	// Keep the old hash for old clients. Bind consent to the request ID, too.
	b, _ := json.Marshal(body)
	return "noema.context.v1\x00" + string(b)
}
