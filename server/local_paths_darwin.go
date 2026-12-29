//go:build darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

func pickLocalPathsNative(ctx context.Context, mode, initialDir string) ([]string, bool, error) {
	if _, err := exec.LookPath("osascript"); err != nil {
		return nil, false, errLocalPickerUnsupported
	}
	var script string
	if mode == "folder" {
		script = `on run argv
	set initDir to ""
	if (count of argv) > 0 then set initDir to item 1 of argv
	if initDir is not "" then
		set chosen to choose folder with prompt "选择本机目录（直引路径）" default location (POSIX file initDir) with multiple selections allowed
	else
		set chosen to choose folder with prompt "选择本机目录（直引路径）" with multiple selections allowed
	end if
	set outLines to {}
	repeat with f in chosen
		set end of outLines to POSIX path of f
	end repeat
	set AppleScript's text item delimiters to linefeed
	return outLines as text
end run`
	} else {
		script = `on run argv
	set initDir to ""
	if (count of argv) > 0 then set initDir to item 1 of argv
	if initDir is not "" then
		set chosen to choose file with prompt "选择本机文件（直引路径）" default location (POSIX file initDir) with multiple selections allowed
	else
		set chosen to choose file with prompt "选择本机文件（直引路径）" with multiple selections allowed
	end if
	set outLines to {}
	repeat with f in chosen
		set end of outLines to POSIX path of f
	end repeat
	set AppleScript's text item delimiters to linefeed
	return outLines as text
end run`
	}

	args := []string{"-e", script}
	if initialDir != "" {
		args = append(args, initialDir)
	}
	cmd := exec.CommandContext(ctx, "osascript", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		errMsg := stderr.String()
		if strings.Contains(errMsg, "(-128)") || strings.Contains(strings.ToLower(errMsg), "user canceled") {
			return nil, true, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && strings.TrimSpace(stdout.String()) == "" {
			return nil, true, nil
		}
		return nil, false, err
	}
	return splitNonEmptyLines(stdout.String()), false, nil
}

func readClipboardPathsNative(ctx context.Context) ([]string, error) {
	if _, err := exec.LookPath("osascript"); err != nil {
		return nil, nil
	}
	jxa := `ObjC.import('AppKit');
var pb = $.NSPasteboard.generalPasteboard;
var classes = $.NSArray.arrayWithObject($.NSURL.class);
var opts = $.NSDictionary.dictionaryWithObjectForKey(true, $.NSPasteboardURLReadingFileURLsOnlyKey);
var objs = pb.readObjectsForClassesOptions(classes, opts);
var out = [];
if (objs && objs.count > 0) {
  var n = Math.min(objs.count, 50);
  for (var i = 0; i < n; i++) {
    var u = objs.objectAtIndex(i);
    if (u && u.isFileURL) {
      var p = ObjC.unwrap(u.path);
      if (p) out.push(p);
    }
  }
}
out.join('\n');`
	tctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, "osascript", "-l", "JavaScript", "-e", jxa)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, nil
	}
	return splitNonEmptyLines(stdout.String()), nil
}

func splitNonEmptyLines(raw string) []string {
	var out []string
	for _, ln := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if t != "" {
			out = append(out, t)
			if len(out) >= localPathsMaxCount {
				break
			}
		}
	}
	return out
}
