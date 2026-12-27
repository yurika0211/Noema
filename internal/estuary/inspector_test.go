package estuary

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInspectorHTTP(t *testing.T) {
	l := openTestLedger(t, t.TempDir())
	attachTestIndex(t, l)
	chat(t, l, "evt", "路线 A", "路线 B")
	mux := http.NewServeMux()
	mux.Handle("/v1/inspector/", http.StripPrefix("/v1/inspector", Inspector(l)))
	request := func(method, path, body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/inspector"+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		out := w.Body.String()
		if strings.Contains(out, "路线 B") || strings.Contains(out, "private-input") {
			t.Fatalf("subject or error leak %s", out)
		}
		return out
	}
	const path = "/records?subject_id=user&namespace=event"
	var got page
	if err := json.Unmarshal([]byte(request("GET", path, "", 200)), &got); err != nil || len(got.Records) != 1 || text(got.Records[0]) != "路线 A" {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range []string{"/records", "/records?namespace=event", "/records?subject_id=other&namespace=event", path + "&status=unknown", path + "&subject_id=character", path + "&q=private-input"} {
		request("GET", bad, "", 400)
	}
	request("GET", "/recall", "", 405)
	request("POST", "/project", "", 415)
	request("POST", "/project", `{"subject_id":"user","event_id":"evt","revision":1,"claim":"fact"}`, 200)
	const search = `{"subject_id":"user","namespace":"event","query":"路线"}`
	if got := request("POST", "/search", search, 200); !strings.Contains(got, `"content":"路线 A"`) {
		t.Fatalf("missing hit %s", got)
	}
	request("POST", "/search", strings.Replace(search, "event", "memory", 1), 400)
	const recall = `{"subject_id":"user","namespace":"memory","query":"路线"}`
	if !strings.Contains(request("POST", "/recall", recall, 200), "路线 A") {
		t.Fatal("projected record missing")
	}
	const revise = `{"subject_id":"user","namespace":"event","event_id":"evt","revision":1,"action":"correct","text":"新观点"}`
	for _, bad := range []string{revise + "{}", strings.Replace(revise, "新观点", strings.Repeat("x", 33000), 1),
		strings.Replace(revise, "}", `,"role":"private-input"}`, 1), strings.Replace(revise, "correct", "guess", 1)} {
		request("POST", "/revise", bad, 400)
	}
	request("POST", "/revise", strings.Replace(revise, "evt", "missing", 1), 404)
	request("POST", "/revise", revise, 200)
	request("POST", "/revise", revise, 409)
	if strings.Contains(request("POST", "/search", search, 200), "路线 A") {
		t.Fatal("stale index")
	}
	if strings.Contains(request("POST", "/recall", recall, 200), "路线 A") {
		t.Fatal("stale result")
	}
	request("POST", "/revise", `{"subject_id":"user","namespace":"event","event_id":"evt","revision":2,"action":"delete"}`, 200)
	after := request("GET", path+"&status=all", "", 200)
	if !strings.Contains(after, `"status":"deleted"`) || strings.Contains(after, "payload") {
		t.Fatalf("bad redaction: %s", after)
	}
}

func TestListCursorBoundedToSubject(t *testing.T) {
	l := openTestLedger(t, t.TempDir())
	for i := 0; i < 4; i++ {
		chat(t, l, fmt.Sprintf("evt%d", i), "user text", "")
	}
	f := Filter{SubjectID: SubjectUser, Namespace: NamespaceEvent, Limit: 2}
	rows, err := l.List(f)
	if err != nil || len(rows) != 2 || rows[0].EventID != "evt2" || rows[1].EventID != "evt3" {
		t.Fatalf("first page %v %v", rows, err)
	}
	f.BeforeID = rows[0].EventID
	rows, err = l.List(f)
	if err != nil || len(rows) != 2 || rows[0].EventID != "evt0" || rows[1].EventID != "evt1" {
		t.Fatalf("next page %v %v", rows, err)
	}
	f.SubjectID = SubjectCharacter
	if _, err := l.List(f); err != errMissing {
		t.Fatalf("cursor escaped scope: %v", err)
	}
}
