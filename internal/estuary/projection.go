package estuary

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// AttachIndex 每次启动从权威账本投影，修复崩溃中断的追加和遗留旧行。
// 索引的写入、查验、修订和查询都串行于同一把账本锁。
func (l *Ledger) AttachIndex(idx *Index) error {
	if l == nil || idx == nil {
		return errInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.dir != idx.dir {
		return errConflict
	}
	l.index = idx
	return l.rebuildLocked(context.Background())
}

// Search 不信任 SQLite 中的来源和正文。只有同主体、同事件、仍有效且逐字
// 匹配的行才参与排序。索引未就绪时返回错误，不降级成跨主体查询。
func (l *Ledger) Search(ctx context.Context, subjectID, query string) ([]Hit, error) {
	if l == nil || !validScope(subjectID, NamespaceEvent) || strings.TrimSpace(query) == "" {
		return nil, errInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.index == nil {
		return nil, fmt.Errorf("estuary: index unavailable")
	}
	if l.indexDirty || (!l.nextTransition.IsZero() && !time.Now().Before(l.nextTransition)) {
		if err := l.rebuildLocked(ctx); err != nil {
			return nil, err
		}
	}
	return l.index.search(ctx, subjectID, query, func(id, content string) bool {
		pos, ok := l.positions[recordKey{subjectID, id}]
		if !ok {
			return false
		}
		r := l.records[pos]
		return r.indexable(time.Now()) && text(r) == content
	})
}

func (r Record) indexable(now time.Time) bool {
	return r.Namespace == NamespaceEvent && r.root() && r.recallable(now) && strings.TrimSpace(text(r)) != ""
}

// 到达下一个生效或失效时刻以后首次查询时重建。每条命中仍会即时查验。
func (l *Ledger) scheduleLocked(r Record, now time.Time) {
	if r.Status != Active || r.Namespace != NamespaceEvent {
		return
	}
	consider := func(t time.Time) {
		if t.After(now) && (l.nextTransition.IsZero() || t.Before(l.nextTransition)) {
			l.nextTransition = t
		}
	}
	consider(r.ValidFrom)
	if r.ValidUntil != nil {
		consider(*r.ValidUntil)
	}
}

func (l *Ledger) rebuildLocked(ctx context.Context) error {
	l.indexDirty = true
	l.nextTransition = time.Time{}
	now := time.Now()
	for _, subject := range []string{SubjectUser, SubjectCharacter} {
		store, err := l.index.subject(subject)
		if err != nil {
			return err
		}
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := l.replaceSubjectLocked(ctx, tx, subject, now); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	l.indexDirty = false
	return nil
}

func (l *Ledger) replaceSubjectLocked(ctx context.Context, tx *sql.Tx, subject string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM texts"); err != nil {
		return err
	}
	for _, r := range l.records {
		if r.SubjectID != subject {
			continue
		}
		l.scheduleLocked(r, now)
		if !r.indexable(now) {
			continue
		}
		if err := l.index.write(ctx, tx, r); err != nil {
			return err
		}
	}
	return nil
}

// 锁内先清除被修订的旧投影。若中途失败，下一次查询必须先重建。
func (l *Ledger) evictLocked(next []Record) error {
	if l.index == nil {
		return nil
	}
	for i, r := range next {
		if r.Namespace != NamespaceEvent || r.Revision == l.records[i].Revision {
			continue
		}
		store, err := l.index.subject(r.SubjectID)
		if err != nil {
			return err
		}
		if _, err := store.db.Exec("DELETE FROM texts WHERE event_id=?", r.EventID); err != nil {
			return err
		}
	}
	return nil
}

func (l *Ledger) indexRecordLocked(r Record) error {
	if l.index == nil {
		return nil
	}
	now := time.Now()
	l.scheduleLocked(r, now)
	if !r.indexable(now) {
		return nil
	}
	store, err := l.index.subject(r.SubjectID)
	if err == nil {
		err = l.index.write(context.Background(), store.db, r)
	}
	if err != nil {
		l.indexDirty = true
	}
	return err
}
