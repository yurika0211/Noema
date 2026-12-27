package estuary

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// RevisionRequest 使用读取时的 revision 做并发检查。replace_ids 只接受同主体、
// 同域、同类的其他事件，任一目标不合法时整次修订失败。
type RevisionRequest struct {
	SubjectID  string     `json:"subject_id"`
	Namespace  string     `json:"namespace"`
	EventID    string     `json:"event_id"`
	Revision   uint64     `json:"revision"`
	Action     string     `json:"action"`
	Text       string     `json:"text,omitempty"`
	ValidUntil *time.Time `json:"valid_until,omitempty"`
	ReplaceIDs []string   `json:"replace_ids,omitempty"`
}

func (l *Ledger) Revise(in RevisionRequest) (Record, error) {
	if l == nil || !validScope(in.SubjectID, in.Namespace) || in.EventID == "" || in.Revision == 0 {
		return Record{}, errInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.writeErr != nil || l.file == nil {
		return Record{}, errConflict
	}
	pos, ok := l.positions[recordKey{in.SubjectID, in.EventID}]
	if !ok || l.records[pos].Namespace != in.Namespace {
		return Record{}, errMissing
	}
	cur := l.records[pos]
	now := time.Now().UTC()
	if cur.Revision != in.Revision || cur.Status == Deleted || (in.Action != "delete" && cur.at(now).Status != Active) {
		return Record{}, errConflict
	}
	if in.Action != "correct" && (in.Text != "" || in.ValidUntil != nil || len(in.ReplaceIDs) > 0) {
		return Record{}, errInvalid
	}

	// 先算出所有受影响的行，写盘成功前不动当前快照。
	changes := map[recordKey]string{cur.key(): in.Action}
	switch in.Action {
	case "correct":
		if strings.TrimSpace(in.Text) == "" || !cur.root() || (in.ValidUntil != nil && !in.ValidUntil.After(now)) {
			return Record{}, errInvalid
		}
		for _, id := range in.ReplaceIDs {
			key := recordKey{cur.SubjectID, id}
			i, ok := l.positions[key]
			if !ok || changes[key] != "" {
				return Record{}, errInvalid
			}
			old := l.records[i]
			if old.Namespace != cur.Namespace || old.at(now).Status != Active || !old.root() ||
				old.Provenance.Domain != cur.Provenance.Domain || old.Provenance.Claim != cur.Provenance.Claim {
				return Record{}, errInvalid
			}
			changes[key] = Superseded
		}
	case "expire":
	case "delete":
		// 同一轮的助手回复可能复述原文，撤回共同事件时两方一起清除。
		sourceID := cur.Provenance.SourceID
		if !cur.root() {
			// 不允许从已被替代的旧投影误删后来纠正的来源。
			source, ok := l.positions[recordKey{cur.SubjectID, sourceID}]
			if !ok || l.records[source].Revision != cur.Provenance.Version {
				return Record{}, errConflict
			}
		}
		for _, subject := range []string{SubjectUser, SubjectCharacter} {
			changes[recordKey{subject, sourceID}] = "delete"
		}
	default:
		return Record{}, errInvalid
	}
	next := slices.Clone(l.records)
	for i, r := range l.records {
		if r.Status == Deleted {
			continue
		}
		action := changes[r.key()]
		if action == "" && !r.root() {
			action = changes[recordKey{r.SubjectID, r.Provenance.SourceID}]
			if action == "correct" {
				action = Superseded
			}
			if r.Status != Active && action != "delete" {
				continue
			}
		}
		if action == "" {
			continue
		}
		r.Revision++
		if r.root() {
			p := *r.Provenance
			p.Version = r.Revision
			r.Provenance = &p
		}
		switch action {
		case "delete":
			r = Record{SubjectID: r.SubjectID, Namespace: r.Namespace, EventID: r.EventID,
				CreatedAt: r.CreatedAt, ValidFrom: r.ValidFrom, Revision: r.Revision,
				ConsentGeneration: r.ConsentGeneration + 1, Status: Deleted}
		case "correct":
			payload := map[string]any{"text": in.Text}
			for _, k := range []string{"role", "run_id"} {
				if v, ok := r.Payload[k]; ok {
					payload[k] = v
				}
			}
			r.Payload = payload
			r.ValidFrom = now
			if in.ValidUntil != nil {
				t := in.ValidUntil.UTC()
				r.ValidUntil = &t
			}
		case "expire":
			r.Status = Expired
			r.ValidUntil = &now
			r.Payload = nil
		case Superseded:
			r.Status = Superseded
			r.Payload = nil
		}
		if err := validate(r); err != nil {
			return Record{}, err
		}
		next[i] = r
	}
	if err := l.evictLocked(next); err != nil {
		l.indexDirty = true
		return Record{}, err
	}
	if err := l.replaceLocked(next); err != nil {
		l.indexDirty = true
		return Record{}, err
	}
	return cloneRecord(next[pos]), l.indexRecordLocked(next[pos])
}

// 低频修订原子替换当前文件，避免 JSONL 的旧行在重启时恢复或留存已删正文。
// 高频追加仍走原有的 append + sync。调用者必须持有 l.mu。
func (l *Ledger) replaceLocked(next []Record) error {
	dir := filepath.Dir(l.path)
	tmp, err := os.CreateTemp(dir, ".events-*.tmp")
	if err != nil {
		return fmt.Errorf("estuary: create revision: %w", err)
	}
	defer func() {
		if l.file != tmp {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	encoder := json.NewEncoder(tmp)
	for _, r := range next {
		if err := encoder.Encode(r); err != nil {
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	info, err := tmp.Stat()
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), l.path); err != nil {
		return fmt.Errorf("estuary: commit revision: %w", err)
	}
	old := l.file
	l.file, l.size, l.records = tmp, info.Size(), next
	if err := old.Close(); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		defer d.Close()
		if err := d.Sync(); err != nil {
			return fmt.Errorf("estuary: sync revision directory: %w", err)
		}
	}
	return nil
}
