package activity

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type replay struct {
	t        *testing.T
	dir      string
	srv      *httptest.Server
	state    archive
	mu       sync.Mutex
	observed []string
}

func start(t *testing.T) *replay {
	r := &replay{t: t, dir: t.TempDir()}
	r.open()
	t.Cleanup(func() { r.srv.Close() })
	return r
}

func (r *replay) open() {
	if r.srv != nil {
		r.srv.Close()
	}
	h, err := OpenWithObserver(r.dir, func(id string, at time.Time, kind string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if at.IsZero() || id == "" {
			r.t.Error("missing observation metadata")
		}
		r.observed = append(r.observed, kind+":"+id)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/v1/activity/", http.StripPrefix("/v1/activity", h))
	r.srv = httptest.NewServer(mux)
	r.get()
}

func (r *replay) request(c *command, code int) string {
	r.t.Helper()
	var resp *http.Response
	var err error
	url := r.srv.URL + "/v1/activity/"
	if c == nil {
		resp, err = http.Get(url)
	} else {
		rev := r.state.Revision
		if c.Revision == nil {
			c.Revision = &rev
		}
		b, _ := json.Marshal(c)
		resp, err = http.Post(url, "application/json", bytes.NewReader(b))
	}
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != code || resp.Header.Get("Cache-Control") != "no-store" {
		r.t.Fatalf("HTTP %d, expected %d: %s, %v", resp.StatusCode, code, data, err)
	}
	if code == 200 {
		r.state = archive{}
		if err := json.Unmarshal(data, &r.state); err != nil {
			r.t.Fatal(err)
		}
	}
	return string(data)
}

func (r *replay) get() string          { r.t.Helper(); return r.request(nil, 200) }
func (r *replay) act(c command) string { r.t.Helper(); return r.request(&c, 200) }
func (r *replay) do(action, id string) string {
	r.t.Helper()
	return r.act(command{Action: action, ID: id})
}

func TestReadingReplayAndDiscovery(t *testing.T) {
	r := start(t)
	r.act(command{Action: "candidate", Title: "桥上的人", Topic: "天气"})
	r.request(&command{Action: "candidate", Title: " 桥上的人 ", Topic: "天气"}, 409)
	r.do("discover", "")
	const first = "风突然停了。桥下的雨为何还没停？"
	const future = "未来的章节藏着一把红伞。"
	c := command{Action: "provide", ID: "book-1", Category: "fiction", Source: "本次测试原创", Format: "txt", Data: []byte(first + "\f" + future)}
	r.request(&c, 400)
	c.Authorized = true
	if s := r.act(c); strings.Contains(s, "桥下") || strings.Contains(s, "红伞") || r.state.Steps != 0 {
		t.Fatal("provision read ahead")
	}
	if s := r.do("step", c.ID); strings.Contains(s, "红伞") {
		t.Fatal("future revealed")
	}
	e := r.state.find(c.ID).Entries[0]
	if e.Location != fmt.Sprintf("bytes [0,%d)", len(first)) || e.Digest != digest([]byte(first)) ||
		e.Quote != "桥下的雨为何还没停？" || e.Bytes != len(first) || e.Tokens != 0 {
		t.Fatalf("evidence: %+v", e)
	}
	r.do("pause", c.ID)
	r.request(&command{Action: "step", ID: c.ID}, 409)
	r.open()
	if s := r.get(); strings.Contains(s, "红伞") || r.state.find(c.ID).Status != "paused" {
		t.Fatal("pause lost")
	}
	r.act(command{Action: "reply", ID: c.ID, Event: e.ID, Reply: "我更在意红伞"})
	for _, topic := range []string{"红伞", "桥下"} {
		r.act(command{Action: "candidate", Title: "关于" + topic, Topic: topic})
	}
	r.do("discover", "")
	if w := r.state.Works[2]; w.RelatedEvent != e.ID || w.Status != "requested" || r.state.Works[1].Status != "candidate" {
		t.Fatal("character interest derived from unread text or user opinion")
	}
	c.ID = r.state.Works[2].ID
	c.Revision = nil
	r.request(&c, 409) // identical resource under another title
	r.do("resume", "book-1")
	rev := r.state.Revision
	r.do("step", "book-1")
	r.request(&command{Action: "step", ID: "book-1", Revision: &rev}, 409)
	r.open()
	w := r.state.find("book-1")
	if w.Status != "complete" || len(w.Entries) != 2 || w.Entries[1].Digest != digest([]byte(future)) ||
		w.Entries[1].Location != fmt.Sprintf("bytes [%d,%d)", len(first)+1, len(first)+1+len(future)) {
		t.Fatalf("resume: %+v", w)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.observed) != 2 || r.observed[0] != "reading:"+e.ID {
		t.Fatal(r.observed)
	}
	t.Logf("reading: %d steps, %d+%d us processing, 0 model tokens, %d failures, %d interventions",
		len(w.Entries), e.Micros, w.Entries[1].Micros, w.Failures, w.Interventions)
}

func TestStoryReplaySeparateOpinionsAndLocalDraft(t *testing.T) {
	r := start(t)
	r.do("story", "")
	if s := r.do("step", "story"); strings.Contains(s, "核对值班簿") || strings.Contains(s, "维修单") {
		t.Fatal("read ahead")
	}
	r.open()
	if s := r.do("step", "story"); strings.Contains(s, "维修单") || strings.Contains(s, "怀表") {
		t.Fatal("ending leaked")
	}
	e := r.state.find("story").Entries[1]
	if len(e.Options) != 2 || e.Choice != e.Options[1] || e.Next != "station/v1/log" {
		t.Fatal(e)
	}
	r.act(command{Action: "reply", ID: "story", Event: e.ID, Reply: e.Options[0]})
	d := command{Action: "draft", ID: "story", Rating: 8, Event: e.ID}
	r.act(d)
	r.request(&d, 409)
	r.request(&command{Action: "publish", ID: "story"}, 400)
	r.open()
	if s := r.do("step", "story"); !strings.Contains(s, "维修单") || strings.Contains(s, "怀表") {
		t.Fatal("wrong route")
	}
	r.open()
	w := r.state.find("story")
	if w.Status != "complete" || w.Entries[2].Location != e.Next || w.Entries[1].Reply != e.Options[0] ||
		!strings.Contains(w.Entries[1].Opinion, e.Options[1]) || len(w.Drafts) != 1 || !strings.Contains(w.Drafts[0].Text, "AI") ||
		strings.Contains(w.Drafts[0].Text, e.Options[0]) || w.Drafts[0].Event != e.ID {
		t.Fatal(w)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.observed) != 3 || r.observed[1] != "story:"+e.ID {
		t.Fatal(r.observed)
	}
	t.Logf("route %s, failures %d, interventions %d; ledger: %+v", w.Save, w.Failures, w.Interventions, w.Entries)
}

type failedEngine struct {
	err   error
	calls int
}

func (f *failedEngine) scene(string) (scene, error) { f.calls++; return scene{}, f.err }

func TestUnknownOutcomeAndRetryLimits(t *testing.T) {
	for _, failure := range []error{errUnknown, errors.New("capture unavailable")} {
		h, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		s := h.(*handler)
		engine := &failedEngine{err: failure}
		s.engine = engine
		rev := 0
		run := func(action string, wantErr bool) *archive {
			t.Helper()
			data, observed, err := s.transact(&command{Revision: &rev, Action: action, ID: "story"})
			if (err != nil) != wantErr || observed != nil {
				t.Fatalf("unexpected mutation: %v %v", observed, err)
			}
			if err != nil {
				return nil
			}
			var a archive
			if json.Unmarshal(data, &a) != nil {
				t.Fatal("bad response")
			}
			rev = a.Revision
			return &a
		}
		run("story", false)
		a := run("step", false)
		if failure != errUnknown {
			if a.Works[0].Status != "paused" {
				t.Fatal("capture failure did not pause")
			}
			run("resume", false)
			a = run("step", false)
		}
		run("resume", true)
		run("step", true)
		w := a.Works[0]
		if w.Status != "needs_help" || w.Help == "" || w.Failures != engine.calls || w.Interventions != engine.calls-1 ||
			a.Steps != 0 || engine.calls > 2 || (failure == errUnknown && engine.calls != 1) {
			t.Fatal(w, engine.calls)
		}
		a.Steps = maxSteps
		w.Status = "ready"
		if err := a.step(nil, engine, w); !errors.Is(err, errLimit) || engine.calls != w.Failures {
			t.Fatal("budget exceeded")
		}
	}
}

func TestChangedSourceAndCorruptArchive(t *testing.T) {
	r := start(t)
	r.act(command{Action: "candidate", Title: "灯塔", Topic: "海"})
	r.do("discover", "")
	r.act(command{Action: "provide", ID: "book-1", Category: "other", Source: "纸本", Format: "txt", Data: []byte("海边"), Authorized: true})
	dir := filepath.Join(r.dir, "activity")
	name := filepath.Join(dir, r.state.Works[0].Resource+".source")
	if err := os.WriteFile(name, []byte("替换"), 0600); err != nil {
		t.Fatal(err)
	}
	r.do("step", "book-1")
	if r.state.Works[0].Status != "paused" || r.state.Steps != 0 {
		t.Fatal("unverified reading")
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(r.dir); err == nil {
		t.Fatal("silently reset corrupt archive")
	}
}

func TestRevisionRaceAndBodyValidation(t *testing.T) {
	h, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	post := func(body, media string) int {
		req := httptest.NewRequest("POST", "/", strings.NewReader(body))
		req.Header.Set("Content-Type", media)
		result := httptest.NewRecorder()
		h.ServeHTTP(result, req)
		return result.Code
	}
	const jsonType = "application/json"
	if post("{}", "text/plain") != 415 || post(`{"inject":"untrusted"}`, jsonType) != 400 ||
		post("{} {}", jsonType) != 400 || post(strings.Repeat("x", (6<<20)+1), jsonType) != 413 {
		t.Fatal("unsafe body accepted")
	}
	results := make(chan int, 10)
	for i := 0; i < 10; i++ {
		go func() { results <- post(`{"revision":0,"action":"story"}`, jsonType) }()
	}
	ok := 0
	for range 10 {
		switch <-results {
		case 200:
			ok++
		case 409:
		default:
			t.Fatal("unexpected status")
		}
	}
	if ok != 1 {
		t.Fatal(ok)
	}
}

func epub(t testing.TB, href string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, content := range map[string]string{
		"mimetype":               "application/epub+zip",
		"META-INF/container.xml": `<container><rootfiles><rootfile full-path="OPS/content.opf"/></rootfiles></container>`,
		"OPS/content.opf":        `<package><manifest><item id="b" href="b.xhtml" media-type="application/xhtml+xml"/><item id="a" href="` + href + `" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="a"/><itemref idref="b"/></spine></package>`,
		"OPS/a.xhtml":            `<html><title>hidden</title><body><script>no</script><p>first</p></body></html>`,
		"OPS/b.xhtml":            `<p>second</p>`,
	} {
		f, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSourceAdapters(t *testing.T) {
	s, err := index("epub", epub(t, "a.xhtml"))
	if err != nil || s.count() != 2 {
		t.Fatal(err)
	}
	for i, want := range []string{"first", "second"} {
		text, loc, err := s.chapter(i)
		if err != nil || text != want || !strings.Contains(loc, "OPS/") {
			t.Fatal(text, loc, err)
		}
	}
	for _, href := range []string{"../a.xhtml", "https://invalid.test/", "%2e%2e/a.xhtml"} {
		if _, err := index("epub", epub(t, href)); err == nil {
			t.Fatal(href)
		}
	}
	for format, raw := range map[string][]byte{
		"txt": []byte("empty\f"), "html": bytes.Repeat([]byte{'x'}, maxChapter+1), "epub": []byte("not a zip"), "pdf": []byte("%PDF"),
	} {
		if _, err := index(format, raw); err == nil {
			t.Fatal(format)
		}
	}
	s, err = index("pdf-text", []byte("first\fsecond"))
	text, loc, e := s.chapter(1)
	if err != nil || e != nil || text != "second" || loc != "page 2 · bytes [6,12)" {
		t.Fatal(text, loc, err, e)
	}
	s, err = index("html", []byte(`<nav>skip</nav><script>no</script><p>one &amp; two</p>`))
	text, _, e = s.chapter(0)
	if err != nil || e != nil || text != "one & two" {
		t.Fatal(text, err, e)
	}
}

func BenchmarkObserveChapter(b *testing.B) {
	sample := bytes.Repeat([]byte("雨停了。钟为什么慢了？\n"), 3500)
	b.SetBytes(int64(len(sample)))
	b.ReportAllocs()
	for b.Loop() {
		s, err := index("txt", sample)
		if err != nil {
			b.Fatal(err)
		}
		text, _, err := s.chapter(0)
		if err != nil {
			b.Fatal(err)
		}
		reflectOn(text, "钟")
	}
}
