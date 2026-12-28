// Package activity keeps Noema's local works and evidence separate from chat.
// All operations run behind the host's bind-key gate. No external publishing.
package activity

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxWorks    = 32
	maxSteps    = 512
	maxFailures = 2
)

type archive struct {
	Revision int     `json:"revision"`
	Works    []*work `json:"works"`
	Steps    int     `json:"steps"`
}

type work struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Kind          string     `json:"kind"`
	Topic         string     `json:"topic,omitempty"`
	Status        string     `json:"status"`
	Reason        string     `json:"reason,omitempty"`
	RelatedEvent  string     `json:"related_event,omitempty"`
	Source        string     `json:"source,omitempty"`
	Format        string     `json:"format,omitempty"`
	Category      string     `json:"category,omitempty"`
	ConsentAt     *time.Time `json:"consent_at,omitempty"`
	Resource      string     `json:"sha256,omitempty"`
	Total         int        `json:"total"`
	Save          string     `json:"save,omitempty"`
	FirstSave     string     `json:"first_save,omitempty"`
	Entries       []entry    `json:"entries"`
	Drafts        []draft    `json:"drafts,omitempty"`
	Failures      int        `json:"failures"`
	Interventions int        `json:"interventions"`
	Attempts      int        `json:"consecutive_failures"`
	Help          string     `json:"help,omitempty"`
}

type entry struct {
	ID        string    `json:"event_id"`
	CreatedAt time.Time `json:"created_at"`
	Location  string    `json:"location"`
	Chapter   string    `json:"chapter,omitempty"`
	Selected  string    `json:"selected,omitempty"`
	Digest    string    `json:"sha256"`
	Bytes     int       `json:"bytes"`
	Quote     string    `json:"quote"`
	Options   []string  `json:"options,omitempty"`
	Choice    string    `json:"choice,omitempty"`
	Next      string    `json:"next_save,omitempty"`
	Opinion   string    `json:"character_opinion"`
	Question  string    `json:"question"`
	Reply     string    `json:"user_opinion,omitempty"`
	Micros    int64     `json:"elapsed_us"`
	Tokens    int       `json:"model_tokens"`
}

type draft struct {
	Review    *exportReview `json:"review,omitempty"`
	Event     string        `json:"event_id"`
	Rating    int           `json:"user_rating"`
	Text      string        `json:"text"`
	CreatedAt time.Time     `json:"created_at"`
}

type command struct {
	Subject      string       `json:"subject_id,omitempty"`
	ReviewDigest string       `json:"review_sha256,omitempty"`
	Revision     *int         `json:"revision"`
	Action       string       `json:"action"`
	ID           string       `json:"id,omitempty"`
	Title        string       `json:"title,omitempty"`
	Topic        string       `json:"topic,omitempty"`
	Source       string       `json:"source,omitempty"`
	Format       string       `json:"format,omitempty"`
	Category     string       `json:"category,omitempty"`
	Data         []byte       `json:"data,omitempty"`
	Authorized   bool         `json:"authorized,omitempty"`
	Event        string       `json:"event_id,omitempty"`
	Reply        string       `json:"reply,omitempty"`
	Rating       int          `json:"rating,omitempty"`
	Save         string       `json:"save,omitempty"`
	Scene        *observation `json:"scene,omitempty"`
}

var (
	errInvalid  = errors.New("invalid action")
	errConflict = errors.New("stale revision, duplicate or unavailable action")
	errLimit    = errors.New("activity budget exhausted")
)

func valid(s string, limit int) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= limit && !strings.ContainsRune(s, 0)
}

func (a *archive) find(id string) *work {
	for _, w := range a.Works {
		if w.ID == id {
			return w
		}
	}
	return nil
}

func (a *archive) add(c command) error {
	if len(a.Works) >= maxWorks {
		return errLimit
	}
	c.Title = strings.TrimSpace(c.Title)
	c.Topic = strings.TrimSpace(c.Topic)
	if c.Action == "story" {
		c.Title = "七分钟的候车室"
	}
	for _, w := range a.Works {
		if strings.EqualFold(w.Title, c.Title) {
			return errConflict
		}
	}
	if c.Action == "story" {
		a.Works = append(a.Works, &work{ID: "story", Title: c.Title, Kind: "story", Source: "Noema · station/v1", Category: "fiction", Status: "ready", Save: "station/v1/1", Total: 3})
		return nil
	}
	if !valid(c.Title, 100) || !valid(c.Topic, 40) {
		return errInvalid
	}
	a.Works = append(a.Works, &work{ID: fmt.Sprintf("book-%d", a.Revision+1), Kind: "reading", Title: c.Title, Topic: c.Topic, Status: "candidate"})
	return nil
}

// Discovery uses only excerpts already observed by the character. User
// reactions and pending/unopened resources do not become character interests.
func (a *archive) discover() error {
	var candidates []*work
	related := map[*work]string{}
	for _, w := range a.Works {
		if w.Status != "candidate" {
			continue
		}
		candidates = append(candidates, w)
		for _, known := range a.Works {
			for _, e := range known.Entries {
				if strings.Contains(strings.ToLower(e.Quote), strings.ToLower(w.Topic)) {
					related[w] = e.ID
				}
			}
		}
	}
	if len(candidates) == 0 {
		return errConflict
	}
	if len(related) > 0 {
		candidates = candidates[:0]
		for _, w := range a.Works {
			if related[w] != "" {
				candidates = append(candidates, w)
			}
		}
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(candidates))))
	if err != nil {
		return err
	}
	w := candidates[n.Int64()]
	w.Status = "requested"
	w.RelatedEvent = related[w]
	w.Reason = "暂时没有相连的阅读线索，从候选中随机探索。"
	if w.RelatedEvent != "" {
		w.Reason = "已观察到「" + w.Topic + "」，想沿着这个问题读下去。"
	}
	return nil
}

func (a *archive) provide(dir *os.Root, w *work, c command) error {
	if w.Status != "requested" {
		return errConflict
	}
	if !c.Authorized || !valid(c.Source, 180) {
		return errInvalid
	}
	switch c.Category {
	case "fiction", "paper", "code", "belief", "other":
	default:
		return errInvalid
	}
	s, err := index(c.Format, c.Data)
	if err != nil {
		return err
	}
	hash := digest(c.Data)
	for _, known := range a.Works {
		if known.Resource == hash {
			return errConflict
		}
	}
	if err := replace(dir, hash+".source", c.Data); err != nil {
		return err
	}
	now := time.Now().UTC()
	w.ConsentAt = &now
	w.Format, w.Source, w.Resource, w.Total, w.Status, w.Category = c.Format, c.Source, hash, s.count(), "ready", c.Category
	return nil
}

func read(dir *os.Root, w *work, e *entry) error {
	raw, err := load(dir, w.Resource+".source", maxSource)
	if err != nil || digest(raw) != w.Resource {
		return errFormat
	}
	s, err := index(w.Format, raw)
	if err != nil || s.count() != w.Total {
		return errFormat
	}
	text, loc, err := s.chapter(len(w.Entries))
	if err != nil {
		return err
	}
	e.Location = loc
	e.Bytes = len(text)
	e.Digest = digest([]byte(text))
	e.Quote, e.Opinion, e.Question = reflectOn(text, w.Topic)
	return nil
}

// Extractive, deterministic reading. Prefer a sentence tied to the topic,
// then a question. No model or network access and no factual inference.
func reflectOn(text, topic string) (quote, opinion, question string) {
	best := -1
	for _, line := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune("。！!\n", r)
	}) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		score := 0
		if strings.ContainsAny(line, "？?") {
			score++
		}
		if strings.Contains(strings.ToLower(line), strings.ToLower(topic)) {
			score += 2
		}
		if score > best {
			best, quote = score, line
		}
	}
	if quote == "" {
		quote = text
	}
	runes := []rune(quote)
	quote = string(runes[:min(100, len(runes))])
	switch {
	case strings.ContainsAny(quote, "？?"):
		opinion = "我想先保留这个问号，看看有没有材料能回答它。"
		question = "你会从哪里找证据？"
	case strings.Contains(strings.ToLower(quote), strings.ToLower(topic)):
		opinion = "这句直接提到了「" + topic + "」，我想顺着这条线索继续。"
		question = "这段和你理解的「" + topic + "」有什么不同？"
	default:
		opinion = "这段还没有直接提到「" + topic + "」，我暂时保留判断。"
		question = "你觉得这段里哪一点值得追问？"
	}
	return
}

func (a *archive) step(dir *os.Root, engine storyEngine, w *work) error {
	if w.Status != "ready" || len(w.Entries) >= w.Total {
		return errConflict
	}
	if a.Steps >= maxSteps {
		return errLimit
	}
	start := time.Now()
	e := entry{ID: "activity_" + rand.Text(), CreatedAt: start.UTC()}
	var err error
	switch w.Kind {
	case "reading":
		err = read(dir, w, &e)
	case "story":
		err = play(engine, w, &e)
	default:
		return errInvalid
	}
	if err != nil {
		w.Attempts++
		w.Failures++
		w.Status = "paused"
		w.Help = "未能核验资源或场景，进度未推进。请检查原始资源或引擎后继续。"
		if errors.Is(err, errUnknown) || w.Attempts >= maxFailures {
			w.Status = "needs_help"
			w.Help = "结果不明或重试次数已用尽。已停机，请人工核对存档与来源。"
		}
		return nil // persist the failed attempt, never a reading event
	}
	a.record(w, e, start)
	return nil
}

func (a *archive) record(w *work, e entry, start time.Time) {
	// Advancing invalidates any pending preview. Retain issued receipts.
	for i := range w.Drafts {
		if r := w.Drafts[i].Review; r != nil && r.IssuedAt == nil {
			w.Drafts[i].Review = nil
		}
	}
	e.Micros = time.Since(start).Microseconds()
	w.Entries = append(w.Entries, e)
	w.Attempts = 0
	w.Help = ""
	a.Steps++
	if len(w.Entries) == w.Total {
		w.Status = "complete"
	}
}

func (w *work) discuss(c command) error {
	for i := range w.Entries {
		e := &w.Entries[i]
		if e.ID != c.Event {
			continue
		}
		if c.Action == "reply" {
			if !valid(c.Reply, 500) {
				return errInvalid
			}
			e.Reply = strings.TrimSpace(c.Reply)
			return nil
		}
		if c.Rating < 1 || c.Rating > 10 {
			return errInvalid
		}
		for _, d := range w.Drafts {
			if d.Event == e.ID {
				return errConflict
			}
		}
		text := fmt.Sprintf("【AI 角色灯織 · 体验至 %d/%d】%s", i+1, w.Total, e.Opinion)
		if w.Format == manualFormat {
			text = fmt.Sprintf("【AI 角色灯織 · 已导入 %d 幕】%s", i+1, e.Opinion)
		}
		w.Drafts = append(w.Drafts, draft{Event: e.ID, Rating: c.Rating, Text: text, CreatedAt: time.Now().UTC()})
		return nil
	}
	return errConflict
}

func (a *archive) apply(dir *os.Root, engine storyEngine, c command) error {
	switch c.Action {
	case "external":
		return a.external(c)
	case "candidate", "story":
		return a.add(c)
	case "discover":
		return a.discover()
	}
	w := a.find(c.ID)
	if w == nil {
		return errInvalid
	}
	switch c.Action {
	case "observe", "uncertain", "confirm_save":
		return a.observe(w, c)
	case "provide":
		return a.provide(dir, w, c)
	case "step":
		return a.step(dir, engine, w)
	case "pause":
		if w.Status != "ready" {
			return errConflict
		}
		w.Status = "paused"
	case "resume":
		if w.Status != "paused" {
			return errConflict
		}
		if w.Attempts > 0 {
			w.Interventions++
		}
		w.Status = "ready"
	case "review", "cancel_review":
		return w.review(c, a.Works)
	case "reply", "draft":
		return w.discuss(c)
	default:
		return errInvalid
	}
	return nil
}
