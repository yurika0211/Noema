package activity

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

var subjectID = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)

// A review belongs to one draft, whose event links to the local evidence.
// IssuedAt records permission and issuance, never receipt or publication.
type exportReview struct {
	Subject    string     `json:"subject_id"`
	Preview    string     `json:"preview"`
	Digest     string     `json:"sha256"`
	PreparedAt time.Time  `json:"prepared_at"`
	IssuedAt   *time.Time `json:"issued_at,omitempty"`
}

// Only the approved numeric subject and fixed templates cross the export
// boundary. Even a character opinion or a draft may contain private labels.
func (w *work) preview(index int, subject string) (string, error) {
	if !subjectID.MatchString(subject) || index < 0 || index >= len(w.Entries) {
		return "", errInvalid
	}
	e := w.Entries[index]
	var unit, comment string
	switch w.Kind {
	case "reading":
		unit = "章"
		switch {
		case strings.ContainsAny(e.Quote, "？?"):
			comment = "我想先保留这个问号，看看有没有材料能回答它。"
		case strings.Contains(strings.ToLower(e.Quote), strings.ToLower(w.Topic)):
			comment = "这句直接提到了阅读主题，我想顺着这条线索继续。"
		default:
			comment = "这段还没有直接提到阅读主题，我暂时保留判断。"
		}
	case "story":
		unit = "幕"
		if len(e.Options) > 0 {
			choice := slices.Index(e.Options, e.Choice)
			if choice < 0 {
				return "", errInvalid
			}
			comment = fmt.Sprintf("从这一幕能看到的选项看，我倾向于第 %d 项。", choice+1)
		} else if w.Format == manualFormat {
			comment = "只凭这一幕，我想先保留判断。"
		} else {
			comment = "我想再回头看看，结尾和开场的钟是怎么呼应的。"
		}
	default:
		return "", errInvalid
	}
	note := struct {
		Format  string `json:"format"`
		Subject string `json:"subject_id"`
		Author  string `json:"author"`
		Comment string `json:"comment"`
	}{
		Format: "noema.bangumi.local/v1", Subject: subject, Author: "AI 角色灯織",
		Comment: fmt.Sprintf("【AI 角色灯織 · 已观察 %d %s】%s", index+1, unit, comment),
	}
	data, err := json.MarshalIndent(note, "", "  ")
	return string(data), err
}

func (w *work) review(c command, works []*work) error {
	index := len(w.Entries) - 1
	if index < 0 || w.Entries[index].ID != c.Event || w.Status == "needs_help" {
		return errConflict
	}
	i := slices.IndexFunc(w.Drafts, func(d draft) bool { return d.Event == c.Event })
	if i < 0 {
		return errConflict
	}
	d := &w.Drafts[i]
	if c.Action == "cancel_review" {
		if d.Review == nil || d.Review.IssuedAt != nil {
			return errConflict
		}
		d.Review = nil
		return nil
	}
	if d.Review != nil {
		return errConflict
	}
	text, err := w.preview(index, c.Subject)
	if err != nil {
		return err
	}
	// Reserve one subject per work. A later chapter must retain its target,
	// and another work cannot overwrite an outstanding or issued note.
	for _, other := range works {
		for _, prior := range other.Drafts {
			if r := prior.Review; r != nil && (w == other) != (r.Subject == c.Subject) {
				return errConflict
			}
		}
	}
	d.Review = &exportReview{Subject: c.Subject, Preview: text, Digest: digest([]byte(text)), PreparedAt: time.Now().UTC()}
	return nil
}

func (w *work) issue(c command) ([]byte, bool, error) {
	if !c.Authorized || c.ReviewDigest == "" {
		return nil, false, errInvalid
	}
	if len(w.Entries) == 0 || w.Entries[len(w.Entries)-1].ID != c.Event || w.Status == "needs_help" {
		return nil, false, errConflict
	}
	for _, d := range w.Drafts {
		r := d.Review
		if d.Event != c.Event || r == nil || c.ReviewDigest != r.Digest {
			continue
		}
		// Restore already recomputed the preview and checked its digest.
		if r.IssuedAt != nil {
			return []byte(r.Preview), false, nil
		}
		now := time.Now().UTC()
		r.IssuedAt = &now
		return []byte(r.Preview), true, nil
	}
	return nil, false, errConflict
}

// Re-derive every reviewed byte on restore. A hand-edited preview, missing
// source, duplicate event, or conflicting target must never be downloadable.
func (w *work) validReviews(owners map[string]*work) bool {
	events := make(map[string]int, len(w.Entries))
	for i, e := range w.Entries {
		if _, exists := events[e.ID]; exists || e.ID == "" {
			return false
		}
		events[e.ID] = i
	}
	subject := ""
	for _, d := range w.Drafts {
		i, ok := events[d.Event]
		if !ok {
			return false
		}
		delete(events, d.Event)
		r := d.Review
		if r == nil {
			continue
		}
		if subject != "" && subject != r.Subject || owners[r.Subject] != nil && owners[r.Subject] != w {
			return false
		}
		expected, err := w.preview(i, r.Subject)
		if err != nil || r.Preview != expected || r.Digest != digest([]byte(expected)) || r.PreparedAt.IsZero() ||
			(r.IssuedAt == nil && i != len(w.Entries)-1) || (r.IssuedAt != nil && r.IssuedAt.IsZero()) {
			return false
		}
		subject = r.Subject
		owners[subject] = w
	}
	return true
}
