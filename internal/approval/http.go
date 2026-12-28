package approval

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode/utf8"
)

// Handler must be mounted behind Noema's bind-key middleware. Strip
// /v1/approval before dispatch. The browser cannot set tool names, paths,
// owner IDs, run IDs, or sources when creating a manual proposal.
func (s *Service) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

type submission struct {
	Goal string `json:"goal"`
	Text string `json:"text"`
	Base string `json:"base_sha256"`
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		http.Error(w, "application/json required", 415)
		return false
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
	if err != nil {
		http.Error(w, "invalid or oversized body", 413)
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if !utf8.Valid(data) || dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid JSON", 400)
		return false
	}
	return true
}

func (s *Service) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "unexpected query", 400)
		return
	}
	var err error
	switch r.Method + " " + r.URL.Path {
	case "GET /":
	case "POST /propose":
		var input submission
		if !decode(w, r, &input) {
			return
		}
		_, err = s.propose(Proposal{
			Owner: owner, SessionID: "local-story", RunID: rand.Text(), ToolCallID: rand.Text(),
			Goal: input.Goal, Text: input.Text, BaseSHA256: input.Base,
		}, "manual")
	case "POST /approve", "POST /reject", "POST /cancel":
		var b Binding
		if !decode(w, r, &b) {
			return
		}
		err = s.decide(strings.TrimPrefix(r.URL.Path, "/"), b)
	default:
		http.NotFound(w, r)
		return
	}
	var v view
	if err == nil {
		v, err = s.snapshot()
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		switch {
		case errors.Is(err, ErrInvalid):
			status = 400
		case errors.Is(err, ErrConflict):
			status = 409
		case errors.Is(err, ErrLimit):
			status = 429
		}
		http.Error(w, http.StatusText(status), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
