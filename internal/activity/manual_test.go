package activity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExternalObservedChainAndRecovery(t *testing.T) {
	r := start(t)
	add := command{Action: "external", Title: "旧船票", Source: "合成测试 · 1", Save: "dock"}
	r.request(&add, 400)
	add.Authorized = true
	add.Revision = nil
	r.act(add)
	const id = "scene-1"
	r.request(&command{Action: "step", ID: id}, 409)
	first := observation{Save: "dock", Chapter: "港口", Dialogue: "时间对得上吗？", Options: []string{"上船", "核对船票"}, Selected: "上船", Next: "deck"}
	c := command{Action: "observe", ID: id, Scene: &first}
	r.request(&c, 400)
	c.Authorized = true
	c.Revision = nil
	r.act(c)
	r.open()
	w := r.state.find(id)
	e := w.Entries[0]
	if w.Save != "deck" || w.Total != 0 || w.Status != "ready" || e.Choice != "核对船票" || e.Selected != "上船" ||
		e.Chapter != "港口" || e.Digest != digest([]byte(first.Dialogue)) || e.Bytes != len(first.Dialogue) || e.Tokens != 0 {
		t.Fatal(w, e)
	}
	if body := r.act(command{Action: "draft", ID: id, Event: e.ID, Rating: 9}); strings.Contains(body, "1/0") {
		t.Fatal("invented total")
	}
	// A fresh command with a stale save halts the work, without replay.
	r.act(c)
	r.open()
	if w := r.state.find(id); w.Status != "needs_help" || w.Save != "deck" || len(w.Entries) != 1 || w.Failures != 1 {
		t.Fatal(w)
	}
	r.request(&command{Action: "resume", ID: id}, 409)
	r.request(&command{Action: "confirm_save", ID: id, Authorized: true, Save: "dock"}, 409)
	confirm := command{Action: "confirm_save", ID: id, Authorized: true, Save: "deck"}
	r.act(confirm)
	first.Save = "deck"
	first.Next = "dock"
	r.act(c)
	if r.state.find(id).Status != "needs_help" {
		t.Fatal("loop accepted")
	}
	r.act(confirm)
	r.do("uncertain", id)
	r.open()
	r.act(confirm)
	r.do("pause", id)
	r.request(&command{Action: "observe", ID: id, Scene: &first, Authorized: true}, 409)
	r.do("resume", id)
	r.act(command{Action: "observe", ID: id, Authorized: true, Scene: &observation{Save: "deck", Chapter: "船头", Dialogue: "海鸥散了。", Final: true}})
	r.open()
	w = r.state.find(id)
	if w.Total != 2 || w.Status != "complete" || w.Interventions != 3 || r.state.Steps != 2 || w.Entries[1].Location != "deck" {
		t.Fatal(w)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.observed) != 2 || r.observed[0] != "story:"+e.ID {
		t.Fatal(r.observed)
	}
	w.Entries[0].Next = "other"
	if w.validManual() {
		t.Fatal("accepted broken chain")
	}
}

func TestManualSceneBoundsAndAuthorization(t *testing.T) {
	r := start(t)
	r.request(&command{Action: "external", Title: "Test", Source: "v1", Authorized: true, Save: "../save"}, 400)
	r.act(command{Action: "external", Title: "Test", Source: "v1", Authorized: true, Save: "A"})
	r.act(command{Action: "story"})
	for _, mutate := range []func(*observation){
		func(o *observation) { o.Options = []string{"a", "a"}; o.Selected = "a" },
		func(o *observation) { o.Options = []string{"a"}; o.Selected = "b" },
		func(o *observation) { o.Dialogue = strings.Repeat("字", 4097) },
		func(o *observation) { o.Next = "" },
		func(o *observation) { o.Final = true },
		func(o *observation) { o.Chapter = "" },
	} {
		o := observation{Save: "A", Next: "B", Chapter: "chapter", Dialogue: "synthetic text"}
		mutate(&o)
		r.request(&command{Action: "observe", ID: "scene-1", Authorized: true, Scene: &o}, 400)
	}
	r.request(&command{Action: "uncertain", ID: "story"}, 409)
	r.get()
	if r.state.Steps != 0 || r.state.find("scene-1").Save != "A" {
		t.Fatal(r.state)
	}
}

func TestManualRestartRejectsChangedEvidence(t *testing.T) {
	r := start(t)
	r.act(command{Action: "external", Title: "合成测试", Source: "v1", Save: "A", Authorized: true})
	c := command{Action: "observe", ID: "scene-1", Authorized: true, Scene: &observation{
		Save: "A", Chapter: "第一幕", Dialogue: "到了吗？", Options: []string{"上船", "核对"}, Selected: "上船", Next: "B",
	}}
	old := r.state.Revision
	r.act(c)
	c.Revision = &old
	r.request(&c, 409)
	initial := r.get()
	if w := r.state.find(c.ID); len(w.Entries) != 1 || w.Save != "B" || w.Status != "ready" {
		t.Fatal("stale retry changed progress")
	}
	for name, change := range map[string]func(*work){
		"save":     func(w *work) { w.Save = "C" },
		"choice":   func(w *work) { w.Entries[0].Choice = w.Entries[0].Selected },
		"dialogue": func(w *work) { w.Entries[0].Quote = "changed" },
		"consent":  func(w *work) { w.ConsentAt = nil },
		"fiction":  func(w *work) { w.Category = "paper" },
	} {
		t.Run(name, func(t *testing.T) {
			var a archive
			if err := json.Unmarshal([]byte(initial), &a); err != nil {
				t.Fatal(err)
			}
			change(a.find(c.ID))
			data, err := json.Marshal(a)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(r.dir, "activity", stateFile), data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(r.dir); err == nil {
				t.Fatal("reopened inconsistent observation")
			}
		})
	}
}
