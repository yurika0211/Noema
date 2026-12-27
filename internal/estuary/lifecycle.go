package estuary

import (
	"crypto/rand"
	"errors"
	"strings"
	"time"
)

const (
	Active     = "active"
	Expired    = "expired"
	Pending    = "pending"
	Draft      = "draft"
	Superseded = "superseded"
	Deleted    = "deleted"

	Interaction = "real_interaction"
	Scene       = "fictional_scene"
	Canon       = "character_canon"
	Fact        = "fact"
	Inference   = "inference"
)

var (
	errInvalid  = errors.New("estuary: invalid request")
	errConflict = errors.New("estuary: revision or status conflict")
	errMissing  = errors.New("estuary: record not found")
)

type recordKey struct{ subject, event string }

func (r Record) key() recordKey { return recordKey{r.SubjectID, r.EventID} }

func validScope(subject, namespace string) bool {
	return (subject == SubjectUser || subject == SubjectCharacter) && validNamespace(namespace)
}

func validFilter(status string) bool {
	switch status {
	case "", "all", Active, Expired, Pending, Draft, Superseded, Deleted:
		return true
	}
	return false
}

// 老账本未记录来源的行只能检查，不能当作事实召回。
func normalize(r Record) Record {
	if r.Revision == 0 {
		r.Revision = 1
	}
	if r.ConsentGeneration == 0 {
		r.ConsentGeneration = 1
	}
	if r.Status == "" {
		r.Status = Active
	}
	if r.ValidFrom.IsZero() {
		r.ValidFrom = r.CreatedAt
	}
	r.ValidFrom = r.ValidFrom.UTC()
	if r.ValidUntil != nil {
		t := r.ValidUntil.UTC()
		r.ValidUntil = &t
	}
	if r.Status == Deleted {
		return r
	}
	var p Provenance
	if r.Provenance != nil {
		p = *r.Provenance
	}
	if p.Source == "" {
		p.Source = SourceSystem
	}
	if p.SourceID == "" {
		p.SourceID = r.EventID
	}
	if p.Version == 0 {
		p.Version = r.Revision
	}
	if p.Domain == "" {
		p.Domain = Interaction
		if p.Fictional {
			p.Domain = Scene
		}
	}
	if p.Domain == Scene || p.Domain == Canon {
		p.Fictional = true
	}
	if p.Claim == "" {
		p.Claim = Inference
		if p.Source == r.SubjectID {
			p.Claim = Fact
		}
	}
	r.Provenance = &p
	return r
}

func (r Record) root() bool {
	return r.Provenance == nil || r.Provenance.SourceID == r.EventID
}

func validateLifecycle(r Record) error {
	if r.Status == Deleted {
		if r.Payload != nil || r.Provenance != nil || r.ConsentGeneration < 2 {
			return errInvalid
		}
		return nil
	}
	switch r.Status {
	case Active, Draft, Expired, Superseded:
	default:
		return errInvalid
	}
	if r.Status != Expired && r.ValidUntil != nil && !r.ValidUntil.After(r.ValidFrom) {
		return errInvalid
	}
	p := r.Provenance
	if p == nil || (p.CharacterID != "" && p.CharacterID != CharacterID) || !validSource(p.Source) || (p.Claim != Fact && p.Claim != Inference) {
		return errInvalid
	}
	if (p.Source == SourceUser || p.Source == SourceCharacter || p.Claim == Fact) && p.Source != r.SubjectID {
		return errInvalid
	}
	if r.root() && p.Version != r.Revision {
		return errInvalid
	}
	switch p.Domain {
	case Interaction:
		if p.Fictional {
			return errInvalid
		}
	case Canon:
		if r.SubjectID != SubjectCharacter {
			return errInvalid
		}
	case Scene:
	default:
		return errInvalid
	}
	if role, ok := r.Payload["role"]; ok && (r.SubjectID == SubjectUser && role != "user" || r.SubjectID == SubjectCharacter && role != "assistant") {
		return errInvalid
	}
	return nil
}

// 残留或手工拼回的旧投影不能覆盖撤回、纠正、过期后的来源。
func (l *Ledger) checkSources() error {
	for _, r := range l.records {
		if r.Status != Active {
			continue
		}
		if r.root() {
			for _, subject := range []string{SubjectUser, SubjectCharacter} {
				if i, ok := l.positions[recordKey{subject, r.EventID}]; ok && l.records[i].Status == Deleted {
					return errConflict
				}
			}
			continue
		}
		p := r.Provenance
		pos, ok := l.positions[recordKey{r.SubjectID, p.SourceID}]
		if !ok || r.Namespace != NamespaceMemory {
			return errConflict
		}
		src := l.records[pos]
		if src.Status != Active || !src.root() || src.Namespace != NamespaceEvent || p.Version != src.Revision ||
			r.ConsentGeneration != src.ConsentGeneration || src.Provenance.Domain != p.Domain ||
			!src.ValidFrom.Equal(r.ValidFrom) || !sameExpiry(src.ValidUntil, r.ValidUntil) {
			return errConflict
		}
		if p.Claim == Fact && (src.Provenance.Claim != Fact || text(src) != text(r)) {
			return errConflict
		}
	}
	return nil
}

func sameExpiry(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// 只返回最新版本。过期和撤回的原文不从检查接口流出。
func (r Record) at(now time.Time) Record {
	if r.Status == Active {
		switch {
		case r.ValidUntil != nil && !now.Before(*r.ValidUntil):
			r.Status = Expired
		case now.Before(r.ValidFrom):
			r.Status = Pending
		}
	}
	if r.Status != Active {
		r.Payload = nil
	}
	return r
}

func text(r Record) string {
	s, _ := r.Payload["text"].(string)
	return s
}

// Recall 只读当前权威记录。按主体和域严格隔离，无外部服务和命中缓存。
func (l *Ledger) Recall(subjectID, namespace, query string) ([]Record, error) {
	query = strings.TrimSpace(query)
	if l == nil || !validScope(subjectID, namespace) || query == "" {
		return nil, errInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	out := make([]Record, 0)
	for i := len(l.records) - 1; i >= 0; i-- {
		r := l.records[i]
		if r.SubjectID != subjectID || r.Namespace != namespace || !r.recallable(now) {
			continue
		}
		if strings.Contains(text(r), query) {
			out = append(out, cloneRecord(r))
			if len(out) == 20 {
				break
			}
		}
	}
	return out, nil
}

func (r Record) recallable(now time.Time) bool {
	return (r.Namespace != NamespaceMemory || !r.root()) && r.at(now).Status == Active && r.Provenance != nil && r.Provenance.Domain == Interaction &&
		!r.Provenance.Fictional && r.Provenance.Claim == Fact && r.Provenance.Source == r.SubjectID
}

type Projection struct {
	SubjectID string `json:"subject_id"`
	EventID   string `json:"event_id"`
	Revision  uint64 `json:"revision"`
	Claim     string `json:"claim"`
	Text      string `json:"text,omitempty"`
}

// ProjectMemory 事实只能逐字取自同一主体的事件。反思文本仅作为推断存档。
func (l *Ledger) ProjectMemory(in Projection) (Record, error) {
	if l == nil || !validScope(in.SubjectID, NamespaceEvent) || in.EventID == "" || in.Revision == 0 {
		return Record{}, errInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.writeErr != nil || l.file == nil {
		return Record{}, errConflict
	}
	i, ok := l.positions[recordKey{in.SubjectID, in.EventID}]
	if !ok || l.records[i].Namespace != NamespaceEvent {
		return Record{}, errMissing
	}
	src := l.records[i]
	now := time.Now().UTC()
	if !src.root() || src.at(now).Status != Active || src.Revision != in.Revision {
		return Record{}, errConflict
	}
	p := *src.Provenance
	switch in.Claim {
	case Fact:
		if in.Text != "" || p.Claim != Fact || strings.TrimSpace(text(src)) == "" {
			return Record{}, errInvalid
		}
		in.Text = text(src)
	case Inference:
		if strings.TrimSpace(in.Text) == "" {
			return Record{}, errInvalid
		}
		p.Claim = Inference
		p.Source = SourceEngine
	default:
		return Record{}, errInvalid
	}
	for _, row := range l.records {
		if row.SubjectID == in.SubjectID && row.Namespace == NamespaceMemory && row.at(now).Status == Active &&
			*row.Provenance == p && text(row) == in.Text {
			return cloneRecord(row), nil
		}
	}
	r := Record{
		EventID: "mem_" + rand.Text(), SubjectID: src.SubjectID, Namespace: NamespaceMemory,
		Kind: "memory_write", Provenance: &p, Payload: map[string]any{"text": in.Text},
		CreatedAt: now, ValidFrom: src.ValidFrom, ValidUntil: src.ValidUntil, Status: Active,
		Revision: 1, ConsentGeneration: src.ConsentGeneration,
	}
	return l.appendLocked(r)
}

// 只处理 JSON 解码器产生的 map 和 slice，避免调用方更改嵌套对象。
func cloneJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, w := range x {
			m[k] = cloneJSON(w)
		}
		return m
	case []any:
		a := make([]any, len(x))
		for i, w := range x {
			a[i] = cloneJSON(w)
		}
		return a
	}
	return v
}
