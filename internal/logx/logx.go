// Package logx appends one line per event to ai-ws's debug log, shared by
// remit and watchd. td monitor redraws over a hook's output the moment it
// exits, so a file is the only place a failed hook stays readable.
package logx

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MaxSize is the size past which Open trims the log to its newer half.
var MaxSize int64 = 1 << 20

var (
	file string
	prog string
)

// Path is the log file under the state directory root.
func Path(root string) string { return filepath.Join(root, "ai-ws.log") }

// Open starts logging to Path(root) as program name, trimming the file first
// when it has grown past MaxSize. Until it is called, Printf does nothing.
func Open(root, name string) {
	file, prog = Path(root), name
	if err := os.MkdirAll(root, 0o755); err != nil {
		file = ""
		return
	}
	trim(file)
}

// Close stops logging; tests use it to keep one test's log out of another's.
func Close() { file, prog = "", "" }

// Printf appends one line. Logging never fails the caller: errors are dropped.
func Printf(format string, args ...any) {
	if file == "" {
		return
	}
	msg := strings.ReplaceAll(fmt.Sprintf(format, args...), "\n", " ⏎ ")
	line := fmt.Sprintf("%s %s[%d] %s\n", time.Now().Format(time.RFC3339), prog, os.Getpid(), msg)
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

// trim keeps the newer half of a log past MaxSize, from a line boundary.
func trim(path string) {
	info, err := os.Stat(path)
	if err != nil || info.Size() <= MaxSize {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	keep := data[len(data)-int(MaxSize/2):]
	if i := strings.IndexByte(string(keep), '\n'); i >= 0 {
		keep = keep[i+1:]
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, keep, 0o644) == nil {
		_ = os.Rename(tmp, path)
	}
}
