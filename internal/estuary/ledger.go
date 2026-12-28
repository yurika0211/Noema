package estuary

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/yurika0211/Noema/internal/revocation"
)

// 稳定主体。session_id 是连续对话，不是主体。
const (
	SubjectUser      = "user"
	SubjectCharacter = "character"
	CharacterID      = "hiori"

	NamespaceMemory   = "memory"
	NamespaceEvent    = "event"
	NamespaceActivity = "activity"
	NamespaceIntent   = "intent"

	KindChatTurn = "chat_turn"

	SourceUser      = "user"
	SourceCharacter = "character"
	SourceEngine    = "engine"
	SourceSystem    = "system"
)

// Provenance 与 docs/estuary-event.schema.json 对齐。
// fictional=true 必须原样保存，不得升格成现实事实。
type Provenance struct {
	Source      string `json:"source,omitempty"`
	SourceID    string `json:"source_id,omitempty"`
	Version     uint64 `json:"version,omitempty"`
	Domain      string `json:"domain,omitempty"`
	Claim       string `json:"claim,omitempty"`
	Fictional   bool   `json:"fictional,omitempty"`
	CharacterID string `json:"character_id,omitempty"`
}

// Record 是一个主体对一个事件的当前版本。两个主体可共享事件 ID。
type Record struct {
	SubjectID         string         `json:"subject_id"`
	Namespace         string         `json:"namespace"`
	EventID           string         `json:"event_id"`
	SessionID         string         `json:"session_id,omitempty"`
	Seq               *int64         `json:"seq,omitempty"`
	ActivityID        string         `json:"activity_id,omitempty"`
	IntentID          string         `json:"intent_id,omitempty"`
	Kind              string         `json:"kind,omitempty"`
	CreatedAt         time.Time      `json:"created_at"`
	Provenance        *Provenance    `json:"provenance,omitempty"`
	Payload           map[string]any `json:"payload,omitempty"`
	Revision          uint64         `json:"revision"`
	ConsentGeneration uint64         `json:"consent_generation"`
	Status            string         `json:"status"`
	ValidFrom         time.Time      `json:"valid_from"`
	ValidUntil        *time.Time     `json:"valid_until,omitempty"`
}

// Filter 约束列表。SubjectID 与 Namespace 必填，避免跨主体扫描。
type Filter struct {
	SubjectID string
	Namespace string
	AfterSeq  *int64
	Status    string
	// Fictional 非空时只返回匹配的虚构标记。nil provenance 视为 fictional=false。
	Fictional *bool
	BeforeID  string
	Limit     int
}

// Ledger 是 Noema 自己的双主体事件账本。
// 文件在 NOEMA_STATE_DIR/estuary/events.jsonl，不写 Lucky HomeDir。
// 同一 event_id 可以有两条记录（user / character），payload 按 subject_id 隔离。
type Ledger struct {
	mu        sync.Mutex
	dir       string
	path      string
	file      *os.File
	size      int64
	records   []Record
	positions map[recordKey]int
	closed    bool
	writeErr  error
	// failAfter 让接下来第 N 次成功写入之后的下一次 Append 失败（N=0 表示下一次就失败）。
	// 只给测试用，用来露出半截 chat_turn，不回滚已写入的行。
	failAfter      int
	failArmed      bool
	index          *Index
	indexDirty     bool
	nextTransition time.Time
	revoked        map[string]revocation.Entry
}

// Open 打开或创建 stateDir 下的账本，并截掉无换行的崩溃残尾。
func Open(stateDir string) (*Ledger, error) {
	stateDir = strings.TrimSpace(stateDir)
	if stateDir == "" {
		return nil, fmt.Errorf("estuary: state dir is required")
	}
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, fmt.Errorf("estuary: resolve state dir: %w", err)
	}
	dir := filepath.Join(abs, "estuary")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("estuary: create ledger dir: %w", err)
	}
	path := filepath.Join(dir, "events.jsonl")
	led := &Ledger{dir: abs, path: path, positions: make(map[recordKey]int)}
	if err := led.load(); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("estuary: open ledger: %w", err)
	}
	led.file = file
	// Recover withdrawals before any reader or index rebuild can see stale rows.
	led.revoked, err = revocation.Read(abs)
	if err == nil && len(led.revoked) > 0 {
		err = led.eraseRevokedLocked()
	}
	if err != nil {
		_ = led.Close()
		return nil, err
	}
	return led, nil
}

// Dir 返回 Noema 状态目录（含 estuary/ 的父目录）。
func (l *Ledger) Dir() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dir
}

// Path 返回 jsonl 路径。
func (l *Ledger) Path() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.path
}

// ArmFailAfter 让接下来成功写入 n 条之后的下一次 Append 失败。n=0 时下一次就失败。
func (l *Ledger) ArmFailAfter(n int) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if n < 0 {
		n = 0
	}
	l.failAfter = n
	l.failArmed = true
}

// Append 仅允许新记录，不能绕过修订检查重写既有事件。
func (l *Ledger) Append(rec Record) (Record, error) {
	if l == nil {
		return Record{}, fmt.Errorf("estuary: nil ledger")
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	} else {
		rec.CreatedAt = rec.CreatedAt.UTC()
	}
	rec = normalize(rec)
	if err := validate(rec); err != nil {
		return Record{}, err
	}
	if rec.Revision != 1 || rec.ConsentGeneration != 1 || (rec.Status != Active && rec.Status != Draft) {
		return Record{}, errInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return Record{}, fmt.Errorf("estuary: ledger closed")
	}
	if l.writeErr != nil {
		return Record{}, l.writeErr
	}
	if l.file == nil {
		return Record{}, fmt.Errorf("estuary: ledger file is not open")
	}
	if !rec.root() || (rec.Namespace == NamespaceMemory && rec.Status != Draft) {
		return Record{}, errInvalid // 派生记录统一经 ProjectMemory 校验来源。
	}
	return l.appendLocked(rec)
}

func (l *Ledger) appendLocked(rec Record) (Record, error) {
	if rec.SessionID != "" && len(l.revoked) != 0 {
		if _, ok := l.revoked[revocation.Digest(rec.SessionID)]; ok {
			return Record{}, revocation.ErrRevoked
		}
	}
	if _, exists := l.positions[rec.key()]; exists {
		return Record{}, errConflict
	}
	// 撤回后，迟到的另一视角也不能重新创建该事件。
	other := SubjectUser
	if rec.SubjectID == SubjectUser {
		other = SubjectCharacter
	}
	if pos, ok := l.positions[recordKey{other, rec.EventID}]; ok {
		peer := l.records[pos]
		if peer.Namespace != rec.Namespace || peer.Status == Deleted || peer.SessionID != rec.SessionID || !rec.root() || !peer.root() {
			return Record{}, errConflict
		}
	}
	if l.failArmed {
		if l.failAfter == 0 {
			l.failArmed = false
			return Record{}, fmt.Errorf("estuary: append record: injected failure")
		}
		l.failAfter--
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return Record{}, fmt.Errorf("estuary: encode record: %w", err)
	}
	// 按落盘格式复制，隔离嵌套 payload 及调用方持有的指针。
	var stored Record
	if err := json.Unmarshal(raw, &stored); err != nil {
		return Record{}, err
	}
	raw = append(raw, '\n')
	if _, err := l.file.Write(raw); err != nil {
		l.writeErr = fmt.Errorf("estuary: append record: %w", err)
		if terr := l.file.Truncate(l.size); terr != nil {
			l.writeErr = fmt.Errorf("%w; rollback truncate failed: %v", l.writeErr, terr)
		} else if serr := l.file.Sync(); serr != nil {
			l.writeErr = fmt.Errorf("%w; rollback sync failed: %v", l.writeErr, serr)
		}
		return Record{}, l.writeErr
	}
	if err := l.file.Sync(); err != nil {
		l.writeErr = fmt.Errorf("estuary: sync record: %w", err)
		return Record{}, l.writeErr
	}
	l.size += int64(len(raw))
	l.positions[stored.key()] = len(l.records)
	l.records = append(l.records, stored)
	return cloneRecord(stored), l.indexRecordLocked(stored)
}

// List 按 subject_id + namespace 返回该主体自己的记录，不包含其他主体的 payload。
func (l *Ledger) List(f Filter) ([]Record, error) {
	if l == nil {
		return nil, fmt.Errorf("estuary: nil ledger")
	}
	if !validScope(f.SubjectID, f.Namespace) || !validFilter(f.Status) {
		return nil, errInvalid
	}
	if f.Status == "" {
		f.Status = Active
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	out := make([]Record, 0)
	end := len(l.records)
	if f.BeforeID != "" {
		pos, ok := l.positions[recordKey{f.SubjectID, f.BeforeID}]
		if !ok || l.records[pos].Namespace != f.Namespace {
			return nil, errMissing
		}
		end = pos
	}
	for i := end - 1; i >= 0; i-- {
		rec := l.records[i]
		if rec.SubjectID != f.SubjectID || rec.Namespace != f.Namespace {
			continue
		}
		rec = rec.at(now)
		if f.Status != "all" && f.Status != rec.Status {
			continue
		}
		if f.AfterSeq != nil {
			if rec.Seq == nil || *rec.Seq <= *f.AfterSeq {
				continue
			}
		}
		if f.Fictional != nil && fictionalOf(rec) != *f.Fictional {
			continue
		}
		out = append(out, cloneRecord(rec))
		if f.Limit > 0 && len(out) == f.Limit {
			break
		}
	}
	slices.Reverse(out)
	return out, nil
}

// Get 返回同一 event_id 下每个主体自己的视角。键是 subject_id，值不混入其他主体 payload。
func (l *Ledger) Get(eventID string) (map[string]Record, error) {
	if l == nil {
		return nil, fmt.Errorf("estuary: nil ledger")
	}
	eventID = strings.TrimSpace(eventID)
	if eventID == "" {
		return nil, fmt.Errorf("estuary: event_id is required")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]Record)
	now := time.Now()
	for _, subject := range []string{SubjectUser, SubjectCharacter} {
		if pos, ok := l.positions[recordKey{subject, eventID}]; ok {
			rec := l.records[pos].at(now)
			if rec.Status == Active {
				out[subject] = cloneRecord(rec)
			}
		}
	}
	return out, nil
}

// Close 关闭账本文件。
func (l *Ledger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}

func (l *Ledger) load() error {
	info, err := os.Stat(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("estuary: stat ledger: %w", err)
	}
	file, err := os.Open(l.path)
	if err != nil {
		return fmt.Errorf("estuary: read ledger: %w", err)
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 64*1024)
	var valid int64
	records := make([]Record, 0)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("estuary: scan ledger: %w", err)
		}
		valid += int64(len(line))
		text := strings.TrimSpace(string(line))
		if text == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(text), &rec); err != nil {
			return fmt.Errorf("estuary: malformed record at offset %d", valid)
		}
		rec = normalize(rec)
		if validate(rec) != nil {
			return fmt.Errorf("estuary: invalid record at offset %d", valid)
		}
		if _, exists := l.positions[rec.key()]; exists {
			return fmt.Errorf("estuary: duplicate record at offset %d", valid)
		}
		l.positions[rec.key()] = len(records)
		records = append(records, rec)
	}
	if valid < info.Size() {
		if err := os.Truncate(l.path, valid); err != nil {
			return fmt.Errorf("estuary: truncate torn tail: %w", err)
		}
	}
	l.size = valid
	l.records = records
	return l.checkSources()
}

func validate(rec Record) error {
	if !validScope(rec.SubjectID, rec.Namespace) || rec.EventID == "" || strings.TrimSpace(rec.EventID) != rec.EventID {
		return errInvalid
	}
	if rec.CreatedAt.IsZero() {
		return fmt.Errorf("estuary: created_at is required")
	}
	if rec.Seq != nil && *rec.Seq < 0 {
		return fmt.Errorf("estuary: seq must be >= 0")
	}
	return validateLifecycle(rec)
}

func validNamespace(ns string) bool {
	switch ns {
	case NamespaceMemory, NamespaceEvent, NamespaceActivity, NamespaceIntent:
		return true
	default:
		return false
	}
}

func validSource(source string) bool {
	switch source {
	case SourceUser, SourceCharacter, SourceEngine, SourceSystem:
		return true
	default:
		return false
	}
}

func fictionalOf(rec Record) bool {
	return rec.Provenance != nil && rec.Provenance.Fictional
}

func cloneRecord(rec Record) Record {
	out := rec
	if rec.Seq != nil {
		seq := *rec.Seq
		out.Seq = &seq
	}
	if rec.Provenance != nil {
		prov := *rec.Provenance
		out.Provenance = &prov
	}
	if rec.ValidUntil != nil {
		t := *rec.ValidUntil
		out.ValidUntil = &t
	}
	if rec.Payload != nil {
		out.Payload = cloneJSON(rec.Payload).(map[string]any)
	}
	return out
}
