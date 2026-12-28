package avatar

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func digest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func writeTest(t testing.TB, dir, path, body string) {
	t.Helper()
	full := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

// No actual artwork, motion data, license or Cubism runtime is needed. Opaque
// bytes exercise the integrity check only; they cannot be used for rendering.
func fixture(t testing.TB, changeModel func(string) string) (dir, manifestJSON string) {
	t.Helper()
	dir = t.TempDir()
	files := []map[string]string{}
	add := func(name, data string) {
		writeTest(t, dir, name, data)
		files = append(files, map[string]string{"path": name, "sha256": digest(data)})
	}
	for _, name := range []string{"LICENSE.txt", "still/hiori-bust.png", "still/hiori-theater.png",
		"live2d/hiori.moc3", "live2d/textures/atlas_00.png", "live2d/motions/idle_breath.motion3.json"} {
		add(name, "SYNTHETIC:"+name)
	}
	var exps []map[string]string
	for _, id := range []string{"neutral", "thinking", "focused", "smile", "shy", "puzzled"} {
		path := "expressions/" + id + ".exp3.json"
		add("live2d/"+path, "SYNTHETIC:"+id)
		exps = append(exps, map[string]string{"Name": id, "File": path})
	}
	refs, err := json.Marshal(exps)
	if err != nil {
		t.Fatal(err)
	}
	model := `{"Version":3,"FileReferences":{
		"Moc":"hiori.moc3","Textures":["textures/atlas_00.png"],"Expressions":` + string(refs) + `,
		"Motions":{"Idle":[{"File":"motions/idle_breath.motion3.json"}]}},
		"Groups":[{"Target":"Parameter","Name":"EyeBlink","Ids":["ParamEyeLOpen"]}]}`
	if changeModel != nil {
		model = changeModel(model)
	}
	add(modelPath, model)
	inventory, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	manifestJSON = `{"schema_version":"noema.character-assets.v1","id":"hiori","version":"0.1.0",
		"display_name":"灯織","license":"LICENSE.txt","attribution":"Test Studio",
		"local_use_allowed":true,"redistribution_allowed":false,
		"live2d":{"model":"live2d/hiori.model3.json","runtime":"cubism5"},
		"stills":{"bust":"still/hiori-bust.png","theater":"still/hiori-theater.png"},
		"expression_ids":["neutral","thinking","focused","smile","shy","puzzled"],
		"motion_ids":["idle_breath","idle_blink"],"files":` + string(inventory) + `}`
	writeTest(t, dir, "manifest.json", manifestJSON)
	return dir, manifestJSON
}

func request(h http.Handler, method, url string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, url, nil))
	return rec
}

func TestStartupSnapshot(t *testing.T) {
	h, err := Open("", "")
	if err != nil {
		t.Fatal(err)
	}
	rec := request(h, "GET", "/")
	if rec.Code != 200 || rec.Body.String() != `{"status":"unavailable"}` {
		t.Fatal(rec)
	}

	dir, raw := fixture(t, nil)
	h, err = Open(dir, digest(raw))
	if err != nil {
		t.Fatal(err)
	}
	rec = request(h, "GET", "/")
	var got status
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || !strictJSON(rec.Body.Bytes(), &got) ||
		got.Status != "verified" || got.ID != "hiori" || got.Attribution != "Test Studio" || got.Version != "0.1.0" ||
		got.Redistribution == nil || *got.Redistribution || !exactIDs(got.Expressions, expressions) || !exactIDs(got.Motions, motions) {
		t.Fatal(rec)
	}
	for _, forbidden := range []string{"SYNTHETIC", "moc3", "LICENSE", "manifest", dir, digest(raw)} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Fatal("exposed package content")
		}
	}
	for _, path := range []string{"/manifest.json", "/LICENSE.txt", "/live2d/hiori.moc3", "/?file=x"} {
		if request(h, "GET", path).Code != 404 {
			t.Fatal(path)
		}
	}
	if request(h, "POST", "/").Code != 405 {
		t.Fatal("accepted write")
	}
	writeTest(t, dir, "live2d/hiori.moc3", "changed")
	if request(h, "GET", "/").Body.String() != rec.Body.String() {
		t.Fatal("snapshot changed")
	}
	if _, err := Open(dir, digest(raw)); err == nil {
		t.Fatal("modified file passed re-audit")
	}
}

func TestFailClosed(t *testing.T) {
	dir, raw := fixture(t, nil)
	pin := digest(raw)
	for _, args := range [][2]string{{dir, ""}, {"", pin}, {".", pin}, {dir, "not-a-digest"}, {dir, digest(raw + " ")}} {
		if h, err := Open(args[0], args[1]); err == nil || h != nil {
			t.Fatal("accepted unpinned bundle")
		}
	}
	for _, tc := range []struct{ name, from, to string }{
		{"schema", "noema.character-assets.v1", "v2"},
		{"character", `"id":"hiori"`, `"id":"other"`},
		{"ambiguous", `"id":"hiori"`, `"ID":"other","id":"hiori"`},
		{"version", "0.1.0", "0.01.0"},
		{"license", `"license":"LICENSE.txt"`, `"license":""`},
		{"attribution", "Test Studio", "    "},
		{"permission", `"local_use_allowed":true`, `"local_use_allowed":false`},
		{"distribution", `"redistribution_allowed":false,`, ""},
		{"duplicate ID", `"focused"`, `"smile"`},
		{"motion", "idle_blink", "walk"},
		{"external", "live2d/hiori.model3.json", "https://example.invalid/file"},
		{"script", `"runtime":"cubism5"`, `"runtime":"cubism5","script":"run.js"`},
		{"escape", `"path":"LICENSE.txt"`, `"path":"../LICENSE.txt"`},
		{"duplicate", `"path":"LICENSE.txt"`, `"path":"live2d/hiori.moc3"`},
		{"file hash", digest("SYNTHETIC:LICENSE.txt"), "xyz"},
		{"trailing", "}]}", "}]}{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := strings.Replace(raw, tc.from, tc.to, 1)
			if s == raw {
				t.Fatal("bad test")
			}
			writeTest(t, dir, "manifest.json", s)
			if _, err := Open(dir, digest(s)); err == nil {
				t.Fatal("accepted invalid manifest")
			}
		})
	}
}

func TestUnsafeModelReferences(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"URL", "textures/atlas_00.png", "https://example.invalid/a.png"},
		{"nested escape", "textures/atlas_00.png", "textures/../../a.png"},
		{"backslash", "textures/atlas_00.png", `textures\\a.png`},
		{"executable", "hiori.moc3", "script.js"},
		{"sound", `"File":"motions/`, `"Sound":"https://example.invalid","File":"motions/`},
		{"parameter", "ParamEyeLOpen", "javascript:unknown"},
		{"unknown script", `"Moc":`, `"Script":"a.js","Moc":`},
		{"mismatched expression", "expressions/smile.exp3.json", "expressions/shy.exp3.json"},
		{"motion", "motions/idle_breath.motion3.json", "motions/walk.motion3.json"},
		{"missing blink", "EyeBlink", "LipSync"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, raw := fixture(t, func(model string) string {
				if !strings.Contains(model, tc.from) {
					t.Fatal("bad test")
				}
				return strings.Replace(model, tc.from, tc.to, 1)
			})
			if _, err := Open(dir, digest(raw)); err == nil {
				t.Fatal("accepted unsafe model")
			}
		})
	}
}

func TestFilesystemLimits(t *testing.T) {
	dir, raw := fixture(t, nil)
	link := filepath.Join(dir, "live2d", "textures")
	if err := os.Rename(link, link+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("textures.old", link); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, digest(raw)); err == nil {
		t.Fatal("followed directory symlink")
	}
	dir, raw = fixture(t, nil)
	license := filepath.Join(dir, "LICENSE.txt")
	if err := os.Rename(license, license+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("LICENSE.txt.old", license); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, digest(raw)); err == nil {
		t.Fatal("followed file symlink")
	}
	raw += strings.Repeat(" ", 64<<10)
	writeTest(t, dir, "manifest.json", raw)
	if _, err := Open(dir, digest(raw)); err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Fatal("manifest size limit not checked", err)
	}
}

func BenchmarkAudit(b *testing.B) {
	dir, raw := fixture(b, nil)
	pin := digest(raw)
	h, err := Open(dir, pin)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("StartupSynthetic", func(b *testing.B) {
		for b.Loop() {
			if _, err := Open(dir, pin); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Status", func(b *testing.B) {
		req := httptest.NewRequest("GET", "/", nil)
		for b.Loop() {
			h.ServeHTTP(httptest.NewRecorder(), req)
		}
	})
}
