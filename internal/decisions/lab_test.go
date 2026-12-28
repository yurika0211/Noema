package decisions

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// Simulated time only advances at explicit checkpoints. Real handlers write and
// reload state, with the timer stopped by the same fixture as the policy tests.
func TestLabContactReplay(t *testing.T) {
	const periods = 12
	const simulatedDay = 24 * time.Hour
	dir := t.TempDir()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	s := openTest(t, dir, &now)
	metrics := map[string]int{"simulated_days": periods * 10}
	var sent []message
	sources := map[string]bool{}
	progress := map[string]string{}
	read := func() view { return request(t, s, "GET", "/", nil, 200) }
	restart := func() {
		t.Helper()
		before := read()
		s = openTest(t, dir, &now)
		s.tick()
		if !reflect.DeepEqual(before, read()) {
			t.Fatalf("%s: changed snapshot on reopen", now)
		}
		metrics["reopens"]++
	}
	checkBudget := func(v view) {
		t.Helper()
		used := 0
		for _, m := range sent {
			if now.Sub(m.At) < simulatedDay {
				used++
			}
		}
		if used != v.Budget.Used || used > 3 || len(v.Inbox) > 64 || len(v.Reminders) > 64 || v.NeedsAttention {
			t.Fatalf("%s: independent rolling total %d, budget %+v", now, used, v.Budget)
		}
		metrics["peak_rolling_contacts"] = max(metrics["peak_rolling_contacts"], used)
	}
	delivered := func(v view, kind, id string) message {
		t.Helper()
		if len(v.Inbox) == 0 {
			t.Fatal("expected a delivery")
		}
		m := v.Inbox[len(v.Inbox)-1]
		if m.Kind != kind || m.Source != id || m.ID == "" || !m.At.Equal(now) || sources[m.Source] || now.Hour() >= 22 || now.Hour() < 8 {
			t.Fatalf("%s: unexpected, repeated or quiet-hours delivery %+v", now, m)
		}
		sources[id] = true
		sent = append(sent, m)
		checkBudget(v)
		metrics[kind]++
		return m
	}
	for block := 0; block < periods; block++ {
		at := func(d, h, m int) {
			next := start.Add(time.Duration(block*10+d)*simulatedDay + time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
			if next.Before(now) {
				t.Fatal("non-monotonic simulation")
			}
			now = next
		}
		at(0, 8, 0)
		p := allowed()
		p.Invitations, p.Suggestions = true, true
		p.QuietFrom, p.QuietTo = "22:00", "08:00"
		if block%2 == 1 {
			p.Mode = "romantic"
		}
		selected := request(t, s, "PUT", "/preferences", p, 200)
		if !selected.SelectedAt.Equal(now) || selected.Preferences != p {
			t.Fatal("mode does not match explicit selection")
		}
		metrics["explicit_selections"]++
		reminderID := schedule(t, s, now.Add(3*time.Hour))
		observe := func(kind, action, reason string) message {
			t.Helper()
			id := fmt.Sprintf("%s-%d", kind, now.Unix())
			before := read()
			dispatch := func() {
				t.Helper()
				var err error
				if kind == "chat" {
					err = ObserveChat(s, id, now)
				} else {
					err = ObserveActivity(s, id, now, kind)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			dispatch()
			v := read()
			if v.Preferences != p || !v.SelectedAt.Equal(selected.SelectedAt) || v.Last == nil || v.Last.Trigger.ID != id || v.Last.Trigger.Kind != kind || !v.Last.Trigger.At.Equal(now) ||
				v.Last.Actual.Action != action || v.Last.Actual.Reason != reason || v.Last.WithoutHistory.Reason == "" {
				t.Fatalf("%s: wanted %s/%s from selected mode, got %+v", now, action, reason, v.Last)
			}
			metrics["triggers"]++
			metrics["trigger_"+kind]++
			metrics["explained"]++
			var result message
			switch action {
			case "invite", "explore":
				if action == "explore" {
					source := v.Last.Actual.Source
					if source == id || progress[source] != kind || v.Last.WithoutHistory.Action != "wait" || v.Last.WithoutHistory.Reason != "insufficient_progress" {
						t.Fatalf("unsupported history effect: %+v", v.Last)
					}
					metrics["history_changes"]++
				} else if v.Last.Actual.Source != id {
					t.Fatal("invitation attributed to wrong chat")
				}
				result = delivered(v, action, id)
			default:
				metrics["expected_silent"]++
				if !reflect.DeepEqual(before.Inbox, v.Inbox) {
					t.Fatalf("%s: silent case changed inbox", now)
				}
				metrics["observed_silent"]++
				checkBudget(v)
			}
			if kind != "chat" {
				progress[id] = kind
			}
			dispatch()
			if !reflect.DeepEqual(v, read()) {
				t.Fatalf("%s: duplicate trigger changed state", now)
			}
			metrics["duplicate_replays"]++
			return result
		}
		at(0, 9, 0)
		invite := observe("chat", "invite", "completed_chat")
		at(0, 9, 5)
		answer := map[string]string{"id": invite.ID, "answer": "decline"}
		declined := request(t, s, "POST", "/respond", answer, 200)
		if !declined.Budget.NextInvite.Equal(now.Add(72 * time.Hour)) {
			t.Fatal("wrong refusal cooldown")
		}
		answer["answer"] = "accept"
		request(t, s, "POST", "/respond", answer, 409)
		restart()
		at(0, 9, 15)
		observe("reading", "wait", "insufficient_progress")
		at(0, 9, 20)
		observe("reading", "explore", "repeated_progress")
		at(0, 9, 25)
		observe("reading", "wait", "soft_limit")
		at(0, 11, 0)
		s.tick()
		delivered(read(), "remind", reminderID)
		restart()
		at(0, 11, 5)
		observe("story", "skip", "daily_limit")
		at(0, 22, 0)
		observe("reading", "skip", "dnd")
		at(1, 12, 0)
		observe("chat", "wait", "cooldown")
		at(1, 12, 10)
		observe("story", "explore", "repeated_progress")
		at(1, 12, 11)
		observe("story", "wait", "repeat_topic")
		at(2, 13, 0)
		observe("reading", "explore", "repeated_progress")
		at(2, 13, 1)
		observe("reading", "wait", "soft_limit")
		at(8, 13, 0)
		observe("story", "wait", "soft_limit")
		if v := read(); v.Budget.AutomaticLimit != 0 {
			t.Fatal("automatic contact after seven idle days")
		}
		at(8, 13, 1)
		expired := observe("chat", "invite", "completed_chat")
		at(8, 14, 1)
		s.tick()
		request(t, s, "POST", "/respond", map[string]string{"id": expired.ID, "answer": "accept"}, 409)
		restart()
		at(9, 21, 55)
		quiet := schedule(t, s, now.Add(5*time.Minute))
		at(9, 22, 0)
		s.tick()
		v := read()
		if len(v.Reminders) == 0 || v.Reminders[len(v.Reminders)-1].ID != quiet || v.Reminders[len(v.Reminders)-1].Skipped != "dnd" {
			t.Fatal("quiet reminder was not suppressed")
		}
		metrics["quiet_reminders"]++
		checkBudget(v)
		restart()
	}
	if metrics["invite"] != 2*periods || metrics["explore"] != 3*periods || metrics["remind"] != periods || len(read().Inbox) != 64 {
		t.Fatalf("incorrect totals: %v", metrics)
	}
	v := request(t, s, "DELETE", "/", nil, 200)
	if v.Preferences.Enabled || len(v.Inbox) != 0 || v.Last != nil || len(v.Reminders) != 0 {
		t.Fatal("clear left visible history")
	}
	restart()
	metrics["duplicate_deliveries"] = len(sent) - len(sources)
	metrics["unexpected_contacts"] = metrics["expected_silent"] - metrics["observed_silent"]
	encoded, err := json.Marshal(metrics)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("NOEMA_LAB contact %s", encoded)
}
