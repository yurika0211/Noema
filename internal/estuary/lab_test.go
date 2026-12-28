package estuary

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/yurika0211/Noema/internal/eventlog"
	"github.com/yurika0211/Noema/internal/protocol"
)

// Keep replay (the original frame) independent from recall (the latest
// consented, same-subject fact). No model is needed to check either contract.
func TestLabContinuityReplay(t *testing.T) {
	const sessions = 24
	dir := t.TempDir()
	metrics := map[string]int{}
	l := openTestLedger(t, dir)
	index := attachTestIndex(t, l)
	openLog := func() *eventlog.Store {
		log, err := eventlog.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := log.Close(); err != nil {
				t.Error(err)
			}
		})
		return log
	}
	log := openLog()
	project := func(subject, id string, revision uint64) {
		t.Helper()
		_, err := l.ProjectMemory(Projection{SubjectID: subject, EventID: id, Revision: revision, Claim: Fact})
		if err != nil {
			t.Fatal(err)
		}
	}
	// A positive hit must point at this precise event version, not simply contain
	// the right substring. Negative checks cover both recall stores and the index.
	check := func(subject, id, query string, revision uint64) {
		t.Helper()
		for _, ns := range []string{NamespaceEvent, NamespaceMemory} {
			rows, err := l.Recall(subject, ns, query)
			if err != nil {
				t.Fatal(err)
			}
			if revision == 0 {
				if len(rows) != 0 {
					t.Fatalf("unexpected fact in %s/%s: %s", subject, ns, query)
				}
				metrics["negative_recall_checks"]++
				continue
			}
			if len(rows) != 1 {
				t.Fatalf("missing or duplicate %s/%s hit for %q", subject, ns, query)
			}
			row := rows[0]
			metrics["retrieved"]++
			if row.SubjectID != subject || text(row) != query || row.Provenance == nil || row.Provenance.Source != subject || row.Provenance.Domain != Interaction || row.Provenance.Claim != Fact {
				t.Fatalf("incorrect attribution: %+v", row)
			}
			metrics["correct_subject_and_text"]++
			if row.Provenance.SourceID != id || row.Provenance.Version != revision {
				t.Fatalf("wrong source version: %+v", row.Provenance)
			}
			metrics["sourced"]++
		}
		if revision == 0 {
			mustHit(t, l, subject, query)
		} else {
			mustHit(t, l, subject, query, query)
		}
	}
	var verifyPrevious func()
	for i := 0; i < sessions; i++ {
		session := fmt.Sprintf("lab-%03d", i)
		user, character := session+"-north", session+"-south"
		revised, fiction, inferred := session+"-west", session+"-moon", session+"-guess"
		appendTurn := func(key, msg, reply string, scene bool) string {
			t.Helper()
			run, replay, err := log.BeginRun("local", session, key, msg)
			if err != nil || replay {
				t.Fatalf("unexpected replay: %v", err)
			}
			env, err := log.Append(session, protocol.Envelope{Type: protocol.TypeDone, ClientRequestID: key, RunID: run, Payload: eventlog.MustPayload(protocol.ContentPayload{Text: reply})})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := AppendChatTurn(l, ChatTurnInput{Envelope: env, UserMessage: msg, AssistantText: reply, Fictional: scene})
			if err != nil || len(rows) != 2 {
				t.Fatalf("turn: %v", err)
			}
			for _, subject := range []string{SubjectUser, SubjectCharacter} {
				project(subject, env.EventID, 1)
			}
			return env.EventID
		}
		id := appendTurn("real", user, character, false)
		appendTurn("scene", fiction, fiction, true)
		if _, err := l.ProjectMemory(Projection{SubjectID: SubjectUser, EventID: id, Revision: 1, Claim: Inference, Text: inferred}); err != nil {
			t.Fatal(err)
		}
		check(SubjectUser, id, user, 1)
		check(SubjectCharacter, id, character, 1)
		action := []string{"correct", "expire", "delete", "keep"}[i%4]
		metrics[action]++
		if action != "keep" {
			c := command(id, action)
			if action == "correct" {
				c.Text = revised
			}
			if _, err := l.Revise(c); err != nil {
				t.Fatal(err)
			}
			if _, err := l.Revise(c); !errors.Is(err, errConflict) {
				t.Fatalf("accepted a stale revision: %v", err)
			}
			if _, err := l.ProjectMemory(Projection{SubjectID: SubjectUser, EventID: id, Revision: 1, Claim: Fact}); !errors.Is(err, errConflict) {
				t.Fatalf("accepted a stale projection: %v", err)
			}
			if action == "correct" {
				project(SubjectUser, id, 2)
			}
		}
		// The next session has now reused both request keys and changed its
		// own facts. Check that the preceding session still has its own view.
		if verifyPrevious != nil {
			metrics["session_transitions"]++
			verifyPrevious()
			metrics["cross_session_recoveries"]++
		}
		verifyPrevious = func() {
			t.Helper()
			prior := log.ForRequest(session, "real")
			if len(prior) != 1 || prior[0].EventID != id || prior[0].SessionID != session || AssistantText(prior[0].Payload) != character {
				t.Fatal("request key contaminated another session")
			}
			for _, ns := range []string{NamespaceEvent, NamespaceMemory} {
				switch action {
				case "keep":
					mustRecall(t, l, SubjectUser, ns, user, user)
				case "correct":
					mustRecall(t, l, SubjectUser, ns, revised, revised)
					mustRecall(t, l, SubjectUser, ns, user)
				default:
					mustRecall(t, l, SubjectUser, ns, user)
				}
				if action == "delete" {
					mustRecall(t, l, SubjectCharacter, ns, character)
				} else {
					mustRecall(t, l, SubjectCharacter, ns, character, character)
				}
			}
		}
		metrics["sessions"]++
		if err := log.Close(); err != nil {
			t.Fatal(err)
		}
		if err := index.Close(); err != nil {
			t.Fatal(err)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		log = openLog()
		l = openTestLedger(t, dir)
		index = attachTestIndex(t, l)
		_, replay, err := log.BeginRun("local", session, "real", user)
		frames, last, snapshotErr := log.Snapshot(session, 0)
		if err != nil || !replay || snapshotErr != nil || last != 2 || len(frames) != 2 || frames[0].EventID != id || AssistantText(frames[0].Payload) != character || AssistantText(frames[1].Payload) != fiction {
			t.Fatalf("original replay mismatch: %s", session)
		}
		metrics["protocol_recoveries"]++
		check(SubjectUser, id, character, 0)
		check(SubjectCharacter, id, user, 0)
		check(SubjectUser, id, inferred, 0)
		for _, subject := range []string{SubjectUser, SubjectCharacter} {
			check(subject, id, fiction, 0)
			metrics["fiction_exclusions"]++
		}
		if action == "keep" {
			check(SubjectUser, id, user, 1)
		} else {
			check(SubjectUser, id, user, 0)
		}
		if action == "correct" {
			check(SubjectUser, id, revised, 2)
			metrics["corrections_retained"]++
		}
		if action == "delete" {
			check(SubjectCharacter, id, character, 0)
			if rows, err := l.Get(id); err != nil || len(rows) != 0 {
				t.Fatal("deleted turn reappeared")
			}
			metrics["deletions_retained"]++
		} else {
			check(SubjectCharacter, id, character, 1)
		}
		metrics["state_recoveries"]++
	}
	encoded, err := json.Marshal(metrics)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("NOEMA_LAB continuity %s", encoded)
}
