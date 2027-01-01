//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

var errCanonicalUNCPath = errors.New("UNC or non-local device path is not permitted")

func isRawUNCOrDevicePath(p string) bool {
	s := strings.TrimSpace(p)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `//`) || strings.HasPrefix(s, `\??\`) {
		return true
	}
	return false
}

// normalizeWinFinalPath strips the extended-length \\?\ prefix returned by
// GetFinalPathNameByHandle and fails closed on UNC (\\?\UNC\, \\UNC\, \\server\share)
// or non-DOS-drive device paths.
func normalizeWinFinalPath(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("empty final path")
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, `\\?\unc\`) ||
		strings.HasPrefix(low, `\\unc\`) ||
		strings.HasPrefix(low, `\\.\`) ||
		strings.HasPrefix(low, `\??\`) {
		return "", fmt.Errorf("%w: %s", errCanonicalUNCPath, s)
	}
	if strings.HasPrefix(s, `\\?\`) {
		s = s[4:]
	}
	lowStripped := strings.ToLower(s)
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `//`) || strings.HasPrefix(lowStripped, `unc\`) {
		return "", fmt.Errorf("%w: %s", errCanonicalUNCPath, raw)
	}
	cleaned := filepath.Clean(s)
	if len(cleaned) < 3 || cleaned[1] != ':' || (cleaned[2] != '\\' && cleaned[2] != '/') {
		return "", fmt.Errorf("%w: %s", errCanonicalUNCPath, raw)
	}
	drive := cleaned[0]
	if !((drive >= 'A' && drive <= 'Z') || (drive >= 'a' && drive <= 'z')) {
		return "", fmt.Errorf("%w: %s", errCanonicalUNCPath, raw)
	}
	return cleaned, nil
}

const (
	winFileNameNormalized = 0x0 // Win32 FILE_NAME_NORMALIZED
	winVolumeNameDOS      = 0x0 // Win32 VOLUME_NAME_DOS
)

func canonicalPathByHandle(h windows.Handle) (string, error) {
	if h == 0 || h == windows.InvalidHandle {
		return "", errors.New("invalid file handle")
	}
	const flags = winFileNameNormalized | winVolumeNameDOS
	buf := make([]uint16, 260)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), flags)
	if err != nil {
		return "", err
	}
	if n == 0 {
		return "", errors.New("GetFinalPathNameByHandle returned empty path")
	}
	if n >= uint32(len(buf)) {
		buf = make([]uint16, n+1)
		n, err = windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), flags)
		if err != nil {
			return "", err
		}
		if n == 0 || n >= uint32(len(buf)) {
			return "", errors.New("GetFinalPathNameByHandle buffer overflow")
		}
	}
	return normalizeWinFinalPath(windows.UTF16ToString(buf[:n]))
}

// evalCanonicalPath resolves symlinks, unprivileged NTFS directory junctions
// (IO_REPARSE_TAG_MOUNT_POINT), volume mount points, subst drives, and 8.3 short names
// via Win32 CreateFile(FILE_FLAG_BACKUP_SEMANTICS) + GetFinalPathNameByHandle.
func evalCanonicalPath(p string) (string, error) {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", os.ErrInvalid
	}
	if isRawUNCOrDevicePath(trimmed) {
		return "", fmt.Errorf("%w: %s", errCanonicalUNCPath, trimmed)
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	if isRawUNCOrDevicePath(abs) {
		return "", fmt.Errorf("%w: %s", errCanonicalUNCPath, abs)
	}
	pPtr, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return "", err
	}
	// DesiredAccess=0 opens a metadata-only handle without triggering read/write sharing
	// conflicts, while FILE_FLAG_BACKUP_SEMANTICS supports both files and directories and
	// resolves all reparse points (symlinks + NTFS junctions).
	h, err := windows.CreateFile(
		pPtr,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return "", &os.PathError{Op: "CreateFile", Path: abs, Err: err}
	}
	defer windows.CloseHandle(h)
	return canonicalPathByHandle(h)
}

// canonicalPathByFile resolves the true normalized path directly from an already-opened
// *os.File handle to defend against TOCTOU reparse-point swaps after os.Open.
func canonicalPathByFile(f *os.File) (string, error) {
	if f == nil {
		return "", os.ErrInvalid
	}
	res, err := canonicalPathByHandle(windows.Handle(f.Fd()))
	runtime.KeepAlive(f)
	return res, err
}
