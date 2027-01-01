//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

var errCanonicalUNCPath = errors.New("UNC or non-local device path is not permitted")

func evalCanonicalPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", os.ErrInvalid
	}
	if strings.HasPrefix(trimmed, `\\`) {
		return "", errCanonicalUNCPath
	}
	resolved, err := filepath.EvalSymlinks(trimmed)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func canonicalPathByFile(f *os.File) (string, error) {
	if f == nil {
		return "", os.ErrInvalid
	}
	return evalCanonicalPath(f.Name())
}
