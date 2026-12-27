// Package paths validates Noema-owned roots before the SDK creates any files.
package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Resolve the existing prefix, including directory symlinks, even when the
// requested leaf has not yet been created. Dangling links fail closed.
func Resolve(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("directory required")
	}
	path, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	suffix := ""
	for {
		_, err := os.Lstat(path)
		if err == nil {
			actual, err := filepath.EvalSymlinks(path)
			if err != nil {
				return "", err
			}
			resolved := filepath.Join(actual, suffix)
			if strings.Contains(strings.ToLower(raw), ".luckyagent") || strings.Contains(strings.ToLower(resolved), ".luckyagent") {
				return "", fmt.Errorf("Noema directories must not use .luckyagent")
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(path) == path {
			return "", err
		}
		suffix = filepath.Join(filepath.Base(path), suffix)
		path = filepath.Dir(path)
	}
}
