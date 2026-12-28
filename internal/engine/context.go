package engine

import (
	"encoding/json"
	"errors"
)

const ContextVersion = "noema.context.v1"
const ContextBudget = 4096 // serialized UTF-8 bytes, not a token estimate

type HostContext struct {
	Resolve func() (Snapshot, error)
}

type Snapshot struct {
	Domain       string `json:"domain,omitempty"`
	Version      string `json:"version"`
	Relationship string `json:"relationship"`
	Source       string `json:"source"`
	BudgetBytes  int    `json:"budget_bytes"`
	Facts        []Fact `json:"quoted_facts,omitempty"`
}
type Fact struct {
	Subject string `json:"subject"`
	Source  string `json:"source"`
	Version uint64 `json:"version"`
	Domain  string `json:"domain"`
	Text    string `json:"text"`
}

func (s Snapshot) Encode() (string, error) {
	if s.Version != ContextVersion || s.BudgetBytes != ContextBudget || s.Source != "noema.preferences" || len(s.Facts) > 4 {
		return "", ErrInvalidRequest
	}
	if s.Domain != "" && s.Domain != "real_interaction" && (s.Domain != "fictional_scene" || len(s.Facts) > 0) {
		return "", ErrInvalidRequest
	}
	switch s.Relationship {
	case "friend", "romantic", "unspecified":
	case "paused":
		if len(s.Facts) > 0 {
			return "", ErrInvalidRequest
		}
	default:
		return "", ErrInvalidRequest
	}
	for _, f := range s.Facts {
		if (f.Subject != "user" && f.Subject != "character") || f.Domain != "real_interaction" || f.Version == 0 || f.Source == "" || f.Text == "" {
			return "", ErrInvalidRequest
		}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	if len(b) > ContextBudget {
		return "", errors.New("host context byte budget exceeded")
	}
	return string(b), nil
}
