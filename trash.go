package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// moveToTrash sends paths to the system Trash rather than deleting them.
// macOS 14 and later ship /usr/bin/trash; on older systems (the app still
// supports macOS 12) Finder's AppleScript delete does the same job. Both
// let the system decide whether a path can be removed and report why not.
func moveToTrash(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	if _, err := os.Stat("/usr/bin/trash"); err == nil {
		out, err := exec.Command("/usr/bin/trash", paths...).CombinedOutput()
		if err == nil {
			return nil
		}
		return trashError(out, err)
	}
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("moving to the Trash is not supported on %s", runtime.GOOS)
	}
	return trashWithFinder(paths)
}

func trashWithFinder(paths []string) error {
	args := []string{"-e", `tell application "Finder"`}
	for _, p := range paths {
		args = append(args, "-e", "delete (POSIX file "+appleScriptString(p)+")")
	}
	args = append(args, "-e", "end tell")
	out, err := exec.Command("/usr/bin/osascript", args...).CombinedOutput()
	if err == nil {
		return nil
	}
	return trashError(out, err)
}

func trashError(out []byte, err error) error {
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return fmt.Errorf("%s: %w", msg, err)
	}
	return err
}

// appleScriptString quotes a path for an AppleScript string literal. Finder
// can be asked to delete names containing quotes, backslashes or newlines.
func appleScriptString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`" & (ASCII character 10) & "`)
		case '\r':
			b.WriteString(`" & (ASCII character 13) & "`)
		case '\t':
			b.WriteString(`" & (ASCII character 9) & "`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
