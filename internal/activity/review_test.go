package activity

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportLocalReviewAndConcurrentIssue(t *testing.T) {
	r := start(t)
	const id = "scene-1"
	r.act(command{Action: "external", Title: "private title", Source: "private source", Save: "privateSave", Authorized: true})
	r.act(command{Action: "observe", ID: id, Authorized: true, Scene: &observation{
		Save: "privateSave", Chapter: "private chapter", Dialogue: "private dialogue?", Options: []string{"private human", "核对 private character"},
		Selected: "private human", Next: "privateNext",
	}})
	event := r.state.find(id).Entries[0].ID
	r.act(command{Action: "reply", ID: id, Event: event, Reply: "private reply"})
	review := command{Action: "review", ID: id, Event: event, Subject: "123"}
	r.request(&review, 409)
	review.Revision = nil
	r.act(command{Action: "draft", ID: id, Event: event, Rating: 9})
	if !strings.Contains(r.state.find(id).Drafts[0].Text, "private character") {
		t.Fatal("test requires a private original draft")
	}
	for _, bad := range []string{"", "0", "01", "-1", "1234567890", "/subject/123", "private"} {
		r.request(&command{Action: "review", ID: id, Event: event, Subject: bad}, 400)
	}
	r.act(review)
	r.open()
	preview := r.state.find(id).Drafts[0].Review
	if preview == nil || preview.IssuedAt != nil || preview.Digest != digest([]byte(preview.Preview)) ||
		strings.Contains(preview.Preview, "private") || strings.Contains(preview.Preview, event) {
		t.Fatal("missing or unsafe preview", preview)
	}
	var note map[string]string
	if json.Unmarshal([]byte(preview.Preview), &note) != nil || len(note) != 4 || note["author"] != "AI 角色灯織" ||
		note["subject_id"] != "123" || note["format"] != "noema.bangumi.local/v1" ||
		!strings.Contains(note["comment"], "AI 角色灯織") || !strings.Contains(note["comment"], "第 2 项") {
		t.Fatal("export contract", note)
	}
	r.request(&command{Action: "export", ID: id, Event: event, ReviewDigest: preview.Digest}, 400)
	r.request(&command{Action: "export", ID: id, Event: event, Authorized: true, ReviewDigest: "different"}, 409)
	r.request(&command{Action: "export", ID: id, Event: "other", Authorized: true, ReviewDigest: preview.Digest}, 409)
	r.do("uncertain", id)
	issue := command{Action: "export", ID: id, Event: event, Authorized: true, ReviewDigest: preview.Digest}
	r.request(&issue, 409)
	r.act(command{Action: "confirm_save", ID: id, Authorized: true, Save: "privateNext"})
	// Simulate clients issuing the same preview at the same revision.
	before := r.state.Revision
	post := func(rev int) int {
		c := issue
		c.Revision = &rev
		b, err := json.Marshal(c)
		if err != nil {
			t.Error(err)
			return 0
		}
		resp, err := http.Post(r.srv.URL+"/v1/activity/", "application/json", bytes.NewReader(b))
		if err != nil {
			t.Error(err)
			return 0
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.Header.Get("Cache-Control") != "no-store" {
			t.Error("bad response", err)
		}
		disposition := resp.Header.Get("Content-Disposition")
		if resp.StatusCode == 200 {
			if string(body) != preview.Preview || disposition != `attachment; filename="noema-bangumi-local.json"` {
				t.Error("unexpected file")
			}
		} else if disposition != "" || strings.Contains(string(body), "private") {
			t.Error("error response leaked data")
		}
		return resp.StatusCode
	}
	const clients = 12
	results := make(chan int, clients)
	for range clients {
		go func() { results <- post(before) }()
	}
	codes := map[int]int{}
	for range clients {
		codes[<-results]++
	}
	if codes[200] != 1 || codes[409] != clients-1 {
		t.Fatal(codes)
	}
	r.open()
	receipt := r.get()
	if r.state.Revision != before+1 || r.state.find(id).Drafts[0].Review.IssuedAt == nil || post(r.state.Revision) != 200 || r.get() != receipt {
		t.Fatal("lost or duplicated issuance")
	}
	r.request(&command{Action: "cancel_review", ID: id, Event: event}, 409)
	r.act(command{Action: "observe", ID: id, Authorized: true, Scene: &observation{
		Save: "privateNext", Chapter: "end", Dialogue: "land", Final: true,
	}})
	issue.Revision = nil
	r.request(&issue, 409)
	next := r.state.find(id).Entries[1].ID
	r.act(command{Action: "draft", ID: id, Event: next, Rating: 5})
	r.request(&command{Action: "review", ID: id, Event: next, Subject: "456"}, 409)
	r.act(command{Action: "review", ID: id, Event: next, Subject: "123"})
	r.open()
	if r.state.Steps != 2 || r.state.find(id).Drafts[0].Review.IssuedAt == nil {
		t.Fatal("progress changed audit")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.observed) != 2 {
		t.Fatal("reviews caused new observations")
	}
	t.Logf("concurrent exports %v, identical re-download, one receipt", codes)
}

func TestReviewConflictCancellationAndTamper(t *testing.T) {
	r := start(t)
	r.act(command{Action: "candidate", Title: "private book", Topic: "private topic"})
	r.do("discover", "")
	r.act(command{Action: "provide", ID: "book-1", Category: "other", Format: "txt", Source: "private source", Authorized: true, Data: []byte("private topic\fend")})
	r.do("story", "")
	draftLatest := func(id string) command {
		r.do("step", id)
		event := r.state.find(id).Entries[0].ID
		r.act(command{Action: "draft", ID: id, Event: event, Rating: 6})
		return command{Action: "review", ID: id, Event: event, Subject: "321"}
	}
	book, story := draftLatest("book-1"), draftLatest("story")
	r.act(book)
	if strings.Contains(r.state.find(book.ID).Drafts[0].Review.Preview, "private") {
		t.Fatal("leaked topic")
	}
	r.request(&story, 409)
	story.Revision = nil
	r.act(command{Action: "cancel_review", ID: book.ID, Event: book.Event})
	r.act(story)
	r.do("step", story.ID)
	if r.state.find(story.ID).Drafts[0].Review != nil {
		t.Fatal("stale preview survived")
	}
	r.act(book)
	review := r.state.find(book.ID).Drafts[0].Review
	review.Preview = "private"
	review.Digest = digest([]byte(review.Preview))
	data, err := json.Marshal(&r.state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "activity", stateFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(r.dir); err == nil {
		t.Fatal("tampered preview accepted")
	}
}
