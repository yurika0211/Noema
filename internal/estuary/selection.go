package estuary

import "time"

// SelectedMemory returns only a live, explicitly projected fact at the
// requested revision. A search hit or a raw chat event is never permission.
func (l *Ledger) SelectedMemory(subject, id string, revision, generation uint64) (Record, error) {
	if l == nil || !validScope(subject, NamespaceMemory) {
		return Record{}, errInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	pos, ok := l.positions[recordKey{subject, id}]
	if !ok || l.closed || l.writeErr != nil {
		return Record{}, errMissing
	}
	r := l.records[pos]
	now := time.Now()
	if r.Namespace != NamespaceMemory || !r.recallable(now) || r.Revision != revision || r.ConsentGeneration != generation || text(r) == "" {
		return Record{}, errConflict
	}
	pos, ok = l.positions[recordKey{subject, r.Provenance.SourceID}]
	if !ok {
		return Record{}, errConflict
	}
	src := l.records[pos]
	if !src.recallable(now) || src.Namespace != NamespaceEvent || src.Revision != r.Provenance.Version || src.ConsentGeneration != generation || text(src) != text(r) {
		return Record{}, errConflict
	}
	return cloneRecord(r), nil
}
