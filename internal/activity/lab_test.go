package activity

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Use the loopback activity fixture with actual resource writes, bounded
// failures and stale HTTP retries. Measure only what the archive reports.
func TestLabActivityReplay(t *testing.T) {
	const chapters = 36
	r := start(t)
	metrics := map[string]int64{}
	restart := func() {
		t.Helper()
		before := r.state
		r.open()
		if !reflect.DeepEqual(before, r.state) {
			t.Fatal("archive changed on restart")
		}
		metrics["reopens"]++
	}
	pages := make([]string, chapters)
	for i := range pages {
		pages[i] = fmt.Sprintf("Route %02d crosses a different bridge", i)
	}
	r.act(command{Action: "candidate", Title: "Bridges", Topic: "bridge"})
	r.do("discover", "")
	id := r.state.Works[0].ID
	r.act(command{Action: "provide", ID: id, Source: "synthetic", Category: "fiction", Format: "txt", Authorized: true, Data: []byte(strings.Join(pages, "\f"))})
	if w := r.state.find(id); w.Total != chapters || len(w.Entries) != 0 {
		t.Fatal("incorrect chapter count or read-ahead")
	}
	for i, expected := range pages {
		if i%12 == 6 {
			// Make only this fixture's resource temporarily unavailable.
			path := filepath.Join(r.dir, "activity", r.state.find(id).Resource+".source")
			if err := os.Rename(path, path+".offline"); err != nil {
				t.Fatal(err)
			}
			r.do("step", id)
			if w := r.state.find(id); w.Status != "paused" || w.Attempts != 1 || len(w.Entries) != i || r.state.Steps != i {
				t.Fatal("unverified source advanced progress")
			}
			restart()
			r.request(&command{Action: "step", ID: id}, 409)
			if err := os.Rename(path+".offline", path); err != nil {
				t.Fatal(err)
			}
			r.do("resume", id)
			metrics["injected_outages"]++
		}
		rev := r.state.Revision
		response := r.do("step", id)
		r.request(&command{Action: "step", ID: id, Revision: &rev}, 409)
		metrics["stale_retries_rejected"]++
		w := r.state.find(id)
		if len(w.Entries) != i+1 || r.state.Steps != i+1 {
			t.Fatal("stale retry advanced twice")
		}
		e := w.Entries[i]
		if e.Bytes != len(expected) || e.Digest != digest([]byte(expected)) || e.Quote != expected ||
			e.Location != fmt.Sprintf("bytes [%d,%d)", i*(len(expected)+1), i*(len(expected)+1)+len(expected)) ||
			(i+1 < chapters && strings.Contains(response, pages[i+1])) {
			t.Fatalf("chapter %d evidence mismatch or future leak", i)
		}
		if i%6 == 2 {
			r.act(command{Action: "reply", ID: id, Event: e.ID, Reply: "I prefer a tunnel"})
			r.act(command{Action: "draft", ID: id, Event: e.ID, Rating: 7})
			r.do("pause", id)
			restart()
			w = r.state.find(id)
			draft := w.Drafts[len(w.Drafts)-1]
			if w.Entries[i].Reply != "I prefer a tunnel" || w.Entries[i].Opinion != e.Opinion || draft.Event != e.ID ||
				!strings.Contains(draft.Text, "AI") || strings.Contains(draft.Text, "tunnel") || !strings.Contains(draft.Text, e.Opinion) {
				t.Fatal("misattributed opinion")
			}
			metrics["independent_opinions"]++
			r.do("resume", id)
		}
	}
	r.do("story", "")
	for i := 0; i < 3; i++ {
		r.do("step", "story")
		restart()
	}
	story := r.state.find("story")
	if len(story.Entries) != 3 || story.Entries[1].Next != "station/v1/log" || story.Entries[2].Location != story.Entries[1].Next {
		t.Fatal("resumed wrong story route")
	}
	var costs []int64
	seen := map[string]bool{}
	for _, w := range r.state.Works {
		if w.Status != "complete" || w.Total != len(w.Entries) {
			t.Fatal("incomplete archive")
		}
		metrics["failed_steps"] += int64(w.Failures)
		metrics["manual_resumes"] += int64(w.Interventions)
		for _, e := range w.Entries {
			if e.ID == "" || seen[w.Kind+":"+e.ID] || e.CreatedAt.IsZero() || e.Digest == "" || e.Location == "" || e.Opinion == "" || e.Bytes <= 0 || e.Micros < 0 || e.Tokens != 0 {
				t.Fatalf("invalid entry: %+v", e)
			}
			seen[w.Kind+":"+e.ID] = true
			metrics[w.Kind]++
			metrics["processed_bytes"] += int64(e.Bytes)
			metrics["model_tokens"] += int64(e.Tokens)
			metrics["processing_us"] += e.Micros
			costs = append(costs, e.Micros)
		}
	}
	r.mu.Lock()
	observed := slices.Clone(r.observed)
	r.mu.Unlock()
	for _, id := range observed {
		if !seen[id] {
			t.Fatalf("duplicate or unmatched observer event %q", id)
		}
		delete(seen, id)
	}
	if len(seen) > 0 || len(observed) != chapters+3 || metrics["injected_outages"] != 3 ||
		metrics["failed_steps"] != metrics["injected_outages"] || metrics["manual_resumes"] != metrics["failed_steps"] {
		t.Fatalf("mismatched counters: %v", metrics)
	}
	slices.Sort(costs)
	metrics["processing_p95_us"] = costs[(95*len(costs)+99)/100-1]
	metrics["successful_steps"] = int64(len(observed))
	encoded, err := json.Marshal(metrics)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("NOEMA_LAB activity %s", encoded)
}
