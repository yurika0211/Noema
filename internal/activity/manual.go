package activity

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const manualFormat = "manual-scene/v1"

// observation describes one already witnessed scene, never a plan, a game
// process or a file to open. Selected is the human's reported action. The
// character's preference is computed without Selected or Next.
type observation struct {
	Save     string   `json:"save"`
	Chapter  string   `json:"chapter"`
	Dialogue string   `json:"dialogue"`
	Options  []string `json:"options,omitempty"`
	Selected string   `json:"selected,omitempty"`
	Next     string   `json:"next_save,omitempty"`
	Final    bool     `json:"final,omitempty"`
}

var saveID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func sceneText(s string, limit int) bool {
	return valid(s, limit) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.Is(unicode.Bidi_Control, r) || (unicode.IsControl(r) && r != '\n' && r != '\t')
	})
}

func (o observation) valid() bool {
	if !saveID.MatchString(o.Save) || !sceneText(o.Chapter, 100) || !sceneText(o.Dialogue, 4096) ||
		len(o.Options) > 12 || (o.Final && (o.Next != "" || len(o.Options) > 0)) || (!o.Final && !saveID.MatchString(o.Next)) {
		return false
	}
	for i, label := range o.Options {
		if !sceneText(label, 100) || strings.TrimSpace(label) != label || slices.Contains(o.Options[:i], label) {
			return false
		}
	}
	if len(o.Options) == 0 {
		return o.Selected == ""
	}
	return slices.Contains(o.Options, o.Selected)
}

func (a *archive) external(c command) error {
	if !c.Authorized || !sceneText(c.Title, 100) || !sceneText(c.Source, 180) || !saveID.MatchString(c.Save) {
		return errInvalid
	}
	if len(a.Works) >= maxWorks {
		return errLimit
	}
	title := strings.TrimSpace(c.Title)
	for _, w := range a.Works {
		if strings.EqualFold(w.Title, title) {
			return errConflict
		}
	}
	now := time.Now().UTC()
	a.Works = append(a.Works, &work{
		ID: fmt.Sprintf("scene-%d", a.Revision+1), Title: title, Kind: "story", Category: "fiction",
		Format: manualFormat, Source: strings.TrimSpace(c.Source), ConsentAt: &now,
		FirstSave: c.Save, Save: c.Save, Status: "ready",
	})
	return nil
}

func (w *work) halt() {
	w.Failures++
	w.Status = "needs_help"
	w.Help = "结果不明或存档顺序有冲突。已停止接收剧情，请人工核对存档，不要重新执行游戏操作。"
}

func (a *archive) observe(w *work, c command) error {
	if w.Format != manualFormat {
		return errConflict
	}
	if c.Action == "confirm_save" {
		if w.Status != "needs_help" || !c.Authorized || c.Save != w.Save {
			return errConflict
		}
		w.Interventions++
		w.Status, w.Help = "ready", ""
		return nil
	}
	if w.Status != "ready" {
		return errConflict
	}
	if c.Action == "uncertain" {
		w.halt()
		return nil
	}
	if a.Steps >= maxSteps || len(w.Entries) >= maxChapters {
		return errLimit
	}
	start := time.Now()
	o := c.Scene
	if !c.Authorized || o == nil || !o.valid() || (len(w.Entries)+1 == maxChapters && !o.Final) {
		return errInvalid
	}
	if o.Save != w.Save || o.Next == w.Save || slices.ContainsFunc(w.Entries, func(e entry) bool { return e.Location == o.Next }) {
		w.halt()
		return nil
	}
	e := entry{
		ID: "activity_" + rand.Text(), CreatedAt: start.UTC(), Location: o.Save, Chapter: o.Chapter,
		Bytes: len(o.Dialogue), Digest: digest([]byte(o.Dialogue)), Quote: o.Dialogue,
		Options: o.Options, Selected: o.Selected, Next: o.Next,
		Opinion: "只凭这一幕，我想先保留判断。", Question: "哪一句最值得回头看？",
	}
	if len(o.Options) > 0 {
		e.Choice = o.Options[choose(o.Dialogue, o.Options)]
		e.Opinion = "从这一幕能看到的选项看，我倾向于「" + e.Choice + "」。"
		e.Question = "你觉得另一个选择会怎样？"
	}
	if o.Final {
		w.Total = len(w.Entries) + 1
	} else {
		w.Save = o.Next
	}
	a.record(w, e, start)
	return nil
}

// An unfinished manual work has no known total. Rebuild the observed save
// chain on restore to reject loops, gaps, and a false completion marker.
func (w *work) validManual() bool {
	if w.Kind != "story" || w.Category != "fiction" || w.ConsentAt == nil || w.ConsentAt.IsZero() ||
		!sceneText(w.Title, 100) || !sceneText(w.Source, 180) || !saveID.MatchString(w.FirstSave) ||
		(w.Status == "needs_help") != (w.Help != "") || len(w.Entries) == maxChapters && w.Total == 0 ||
		len(w.Entries) > maxChapters || w.Total != 0 && w.Total != len(w.Entries) {
		return false
	}
	switch w.Status {
	case "ready", "paused", "needs_help", "complete":
	default:
		return false
	}
	save := w.FirstSave
	seen := map[string]bool{}
	for i, e := range w.Entries {
		final := w.Total == i+1
		o := observation{e.Location, e.Chapter, e.Quote, e.Options, e.Selected, e.Next, final}
		if e.ID == "" || e.CreatedAt.IsZero() || e.Location != save || seen[save] || !o.valid() || e.Bytes != len(e.Quote) ||
			digest([]byte(e.Quote)) != e.Digest ||
			(len(e.Options) == 0 && e.Choice != "") ||
			(len(e.Options) > 0 && e.Choice != e.Options[choose(e.Quote, e.Options)]) {
			return false
		}
		seen[save] = true
		if !final {
			save = e.Next
			if seen[save] {
				return false
			}
		}
	}
	return save == w.Save
}
