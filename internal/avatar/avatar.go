// Package avatar audits an operator-pinned local Hiori package. It never
// publishes files or invokes a renderer. The launcher supplies authentication.
package avatar

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

type status struct {
	Status         string   `json:"status"`
	ID             string   `json:"id,omitempty"`
	Version        string   `json:"version,omitempty"`
	Attribution    string   `json:"attribution,omitempty"`
	Redistribution *bool    `json:"redistribution_allowed,omitempty"`
	Expressions    []string `json:"expression_ids,omitempty"`
	Motions        []string `json:"motion_ids,omitempty"`
}

// Open takes a read-only startup snapshot. Both settings absent is the normal
// silhouette-only mode. A partially configured or untrusted bundle fails closed.
func Open(dir, manifestSHA256 string) (http.Handler, error) {
	s := status{Status: "unavailable"}
	if dir != "" || manifestSHA256 != "" {
		// Reject UNC and device paths before any filesystem access on Windows.
		if !filepath.IsAbs(dir) || strings.HasPrefix(filepath.ToSlash(dir), "//") || !validDigest(manifestSHA256) {
			return nil, errors.New("avatar: require absolute NOEMA_AVATAR_DIR and lowercase NOEMA_AVATAR_SHA256")
		}
		dir = filepath.Clean(dir)
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			return nil, errors.New("avatar: invalid package directory")
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, errors.New("avatar: cannot open package directory")
		}
		defer root.Close()
		m, err := verify(root, manifestSHA256)
		if err != nil {
			return nil, fmt.Errorf("avatar: %w", err)
		}
		s = status{
			Status: "verified", ID: m.ID, Version: m.Version, Attribution: m.Attribution,
			Redistribution: m.Redistribution, Expressions: m.Expressions, Motions: m.Motions,
		}
	}
	body, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path != "/" || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}), nil
}

func validDigest(s string) bool {
	if len(s) != sha256.Size*2 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Call only with names from the local profile. Check every component, including
// in-root symlinks. os.Root also prevents traversal outside the package on open.
func checkFile(root *os.Root, name, digest string, dst io.Writer, limit int64) (int64, error) {
	invalid := fmt.Errorf("invalid, missing or oversized %s", name)
	for part := filepath.Dir(name); part != "."; part = filepath.Dir(part) {
		if d, err := root.Lstat(part); err != nil || !d.IsDir() {
			return 0, invalid
		}
	}
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > limit {
		return 0, invalid
	}
	f, err := root.Open(name)
	if err != nil {
		return 0, invalid
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return 0, invalid
	}
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(h, dst), io.LimitReader(f, info.Size()+1))
	if err != nil || size != info.Size() || hex.EncodeToString(h.Sum(nil)) != digest {
		return 0, fmt.Errorf("integrity check failed for %s", name)
	}
	return size, nil
}

func verify(root *os.Root, pin string) (*manifest, error) {
	var raw bytes.Buffer
	if _, err := checkFile(root, "manifest.json", pin, &raw, 64<<10); err != nil {
		return nil, err
	}
	var m manifest
	if !strictJSON(raw.Bytes(), &m) || !m.valid() {
		return nil, errors.New("invalid manifest, permissions or ID lists")
	}
	hashes := make(map[string]string)
	for _, f := range m.Files {
		if hashes[f.Path] != "" || !validDigest(f.SHA256) {
			return nil, errors.New("invalid or duplicate file digest entry")
		}
		hashes[f.Path] = f.SHA256
	}

	raw.Reset()
	if _, err := checkFile(root, modelPath, hashes[modelPath], &raw, 256<<10); err != nil {
		return nil, err
	}
	delete(hashes, modelPath)
	var model model3
	if !strictJSON(raw.Bytes(), &model) {
		return nil, errors.New("invalid model descriptor")
	}
	required, err := model.requiredFiles(&m)
	if err != nil {
		return nil, err
	}
	if len(required) != len(hashes) {
		return nil, errors.New("manifest inventory differs from package references")
	}
	var remaining int64 = 256 << 20
	for _, name := range required {
		digest, ok := hashes[name]
		if !ok {
			return nil, fmt.Errorf("missing or repeated reference to %s", name)
		}
		delete(hashes, name)
		var dst io.Writer = io.Discard
		limit := min(remaining, 64<<20)
		if name == "LICENSE.txt" {
			raw.Reset()
			dst = &raw
			limit = min(limit, 64<<10)
		}
		n, err := checkFile(root, name, digest, dst, limit)
		if err != nil {
			return nil, err
		}
		if name == "LICENSE.txt" && (!utf8.Valid(raw.Bytes()) || len(bytes.TrimSpace(raw.Bytes())) == 0 || bytes.IndexByte(raw.Bytes(), 0) >= 0) {
			return nil, errors.New("expected non-empty UTF-8 license text")
		}
		remaining -= n
	}
	return &m, nil
}
