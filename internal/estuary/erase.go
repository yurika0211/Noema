package estuary

import (
	"context"
	"slices"

	"github.com/yurika0211/Noema/internal/revocation"
)

// Callers have already incremented the revision. Discard all free text,
// session details, claims and provenance, including superseded revisions.
func tombstone(r Record) Record {
	return Record{SubjectID: r.SubjectID, Namespace: r.Namespace, EventID: r.EventID,
		CreatedAt: r.CreatedAt, ValidFrom: r.ValidFrom, Revision: r.Revision,
		ConsentGeneration: r.ConsentGeneration + 1, Status: Deleted}
}

// EraseSession is deliberately separate from single-event revisions. Publish
// the durable withdrawal while the ledger is locked so a partial failure can
// never expose the old records to recall, inspection or projection.
func (l *Ledger) EraseSession(id string, reserve func() (bool, error)) error {
	if !revocation.Valid(id) || reserve == nil {
		return errInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.file == nil || l.writeErr != nil {
		return errConflict
	}
	published, err := reserve()
	if !published {
		return err
	}
	l.revoked[revocation.Digest(id)] = revocation.Entry{}
	if redactErr := l.eraseRevokedLocked(); redactErr != nil {
		return redactErr
	}
	return err
}

func (l *Ledger) eraseRevokedLocked() error {
	sources := map[string]bool{}
	for _, r := range l.records {
		if r.SessionID == "" || r.Status == Deleted {
			continue
		}
		if _, ok := l.revoked[revocation.Digest(r.SessionID)]; ok {
			sources[r.EventID] = true
		}
	}
	if len(sources) > 0 {
		next := slices.Clone(l.records)
		for i, r := range next {
			// ProjectMemory deliberately carries no session ID. Follow SourceID
			// regardless of the projection's revision, expiration or subject.
			if r.Status != Deleted && (sources[r.EventID] || (!r.root() && sources[r.Provenance.SourceID])) {
				r.Revision++
				next[i] = tombstone(r)
			}
		}
		if err := l.evictLocked(next); err != nil {
			l.indexDirty = true
		}
		if err := l.replaceLocked(next); err != nil {
			// The consent journal, not the old file, is authoritative. Block writes
			// until a reopen can finish the rewrite; all reads see redacted rows.
			l.records = next
			l.indexDirty = true
			l.writeErr = err
			return err
		}
	}
	if l.index != nil && l.indexDirty {
		return l.rebuildLocked(context.Background())
	}
	return nil
}
