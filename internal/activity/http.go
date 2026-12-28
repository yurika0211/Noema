package activity

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const stateFile = "archive.json"
const maxArchive = 8 << 20

type handler struct {
	mu      sync.Mutex
	dir     string
	engine  storyEngine
	observe func(string, time.Time, string)
}

// Open returns a single-writer HTTP handler. Mount behind Noema's bind-key
// middleware at /v1/activity/ with /v1/activity stripped.
func Open(stateDir string) (http.Handler, error) {
	return OpenWithObserver(stateDir, nil)
}

// OpenWithObserver reports only durable, newly observed entries, without
// chapter text, dialogue or user comments. The observer is not a replay log.
func OpenWithObserver(stateDir string, observe func(string, time.Time, string)) (http.Handler, error) {
	if stateDir == "" {
		return nil, errInvalid
	}
	dir := filepath.Join(stateDir, "activity")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	h := &handler{dir: dir, engine: station{}, observe: observe}
	_, _, err := h.transact(nil)
	if err != nil {
		return nil, err
	}
	return h, nil
}

func load(dir *os.Root, name string, limit int64) ([]byte, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errLimit
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, errLimit
	}
	return data, err
}

func replace(dir *os.Root, name string, data []byte) error {
	tmp := ".new-" + rand.Text()
	f, err := dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return dir.Rename(tmp, name)
}

func restore(dir *os.Root) (*archive, error) {
	data, err := load(dir, stateFile, maxArchive)
	if errors.Is(err, os.ErrNotExist) {
		return &archive{Works: []*work{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var a archive
	if json.Unmarshal(data, &a) != nil || a.Revision < 1 || len(a.Works) == 0 || len(a.Works) > maxWorks {
		return nil, errInvalid
	}
	steps := 0
	owners := map[string]*work{}
	for _, w := range a.Works {
		if w == nil || w.ID == "" || (w.Format != manualFormat && w.Total < len(w.Entries)) || w.Total > maxChapters ||
			(w.Status == "complete") != (w.Total > 0 && len(w.Entries) == w.Total) {
			return nil, errInvalid
		}
		if w.Format == manualFormat {
			if !w.validManual() {
				return nil, errInvalid
			}
		} else if w.Kind == "story" {
			save := "station/v1/1"
			for _, e := range w.Entries {
				if e.Location != save {
					return nil, errInvalid
				}
				if e.Next != "" {
					save = e.Next
				}
			}
			if w.Save != save {
				return nil, errInvalid
			}
		}
		if !w.validReviews(owners) {
			return nil, errInvalid
		}
		steps += len(w.Entries)
	}
	if steps != a.Steps || steps > maxSteps {
		return nil, errInvalid
	}
	return &a, nil
}

// Reload inside the critical section. A write error automatically discards
// uncommitted changes. Revision guards also cover lost HTTP responses.
func (h *handler) transact(c *command) ([]byte, *work, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	info, err := os.Lstat(h.dir)
	if err != nil || !info.IsDir() {
		return nil, nil, errInvalid
	}
	dir, err := os.OpenRoot(h.dir)
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	a, err := restore(dir)
	if err != nil {
		return nil, nil, err
	}
	var observed *work
	var download []byte
	if c != nil {
		if c.Revision == nil || *c.Revision != a.Revision {
			return nil, nil, errConflict
		}
		before := a.Steps
		if c.Action == "export" {
			w := a.find(c.ID)
			if w == nil {
				return nil, nil, errInvalid
			}
			var changed bool
			download, changed, err = w.issue(*c)
			if err != nil || !changed {
				return download, nil, err
			}
		} else if err := a.apply(dir, h.engine, *c); err != nil {
			return nil, nil, err
		}
		if a.Steps > before {
			observed = a.find(c.ID)
		}
		a.Revision++
	}
	data, err := json.Marshal(a)
	if err != nil {
		return nil, nil, err
	}
	if len(data) > maxArchive {
		return nil, nil, errLimit
	}
	if c != nil {
		if err := replace(dir, stateFile, data); err != nil {
			return nil, nil, err
		}
	}
	// No attachment leaves the handler until the receipt is durable.
	if download != nil {
		return download, nil, nil
	}
	return data, observed, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.Path != "/" || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	var c *command
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			http.Error(w, "application/json required", 415)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 6<<20))
		if err != nil {
			http.Error(w, "invalid or oversized body", 413)
			return
		}
		d := json.NewDecoder(bytes.NewReader(body))
		d.DisallowUnknownFields()
		c = &command{}
		if d.Decode(c) != nil || d.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid JSON", 400)
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", 405)
		return
	}
	data, observed, err := h.transact(c)
	if err != nil {
		switch {
		case errors.Is(err, errLimit):
			http.Error(w, errLimit.Error(), 429)
		case errors.Is(err, errConflict):
			http.Error(w, errConflict.Error(), 409)
		case errors.Is(err, errFormat), errors.Is(err, errInvalid):
			http.Error(w, err.Error(), 400)
		default:
			http.Error(w, "activity storage unavailable", 500)
		}
		return
	}
	if observed != nil && h.observe != nil {
		e := observed.Entries[len(observed.Entries)-1]
		h.observe(e.ID, e.CreatedAt, observed.Kind)
	}
	if c != nil && c.Action == "export" {
		w.Header().Set("Content-Disposition", `attachment; filename="noema-bangumi-local.json"`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}
