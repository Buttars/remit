package state

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Migration moves the state layout from version To-1 to To.
type Migration struct {
	To  int
	Run func(s Store) error
}

// migrations is every layout change, in order; the layout's current version
// is the last one's To.
var migrations []Migration

// Current is the state layout version this binary writes.
func Current() int { return current(migrations) }

func current(ms []Migration) int {
	if len(ms) == 0 {
		return 0
	}
	return ms[len(ms)-1].To
}

// NewerError refuses state whose layout a newer binary wrote.
type NewerError struct {
	Root        string
	Found, Mine int
}

func (e NewerError) Error() string {
	return fmt.Sprintf("state in %s has layout version %d, newer than this remit's %d: run the newer remit", e.Root, e.Found, e.Mine)
}

func (s Store) versionPath() string { return s.path("version") }

// Version is the layout version recorded in the state directory, 0 when it
// has none.
func (s Store) Version() (int, error) {
	v, _, err := s.version()
	return v, err
}

func (s Store) version() (v int, ok bool, err error) {
	data, err := os.ReadFile(s.versionPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	v, err = strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w: %w", s.versionPath(), errCorrupt, err)
	}
	return v, true, nil
}

func (s Store) setVersion(v int) error {
	p := s.versionPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(v)+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// Prepare brings the state up to this binary's layout before a command uses
// it, and refuses a layout from a newer binary.
func (s Store) Prepare() error { return s.migrate(migrations) }

func (s Store) migrate(ms []Migration) error {
	mine := current(ms)
	v, ok, err := s.version()
	if err != nil {
		return err
	}
	if v > mine {
		return NewerError{Root: s.Root, Found: v, Mine: mine}
	}
	if ok && v == mine {
		return nil
	}
	unlock, err := s.Lock("migrate")
	if err != nil {
		return err
	}
	defer unlock()
	// Another command may have migrated while this one waited for the lock.
	if v, ok, err = s.version(); err != nil {
		return err
	}
	if v > mine {
		return NewerError{Root: s.Root, Found: v, Mine: mine}
	}
	if v == mine {
		if ok {
			return nil
		}
		return s.setVersion(mine)
	}
	if err := s.backup(v); err != nil {
		return fmt.Errorf("backing up state before migrating from version %d: %w", v, err)
	}
	for _, m := range ms {
		if m.To <= v {
			continue
		}
		if err := m.Run(s); err != nil {
			return fmt.Errorf("migrating state to version %d: %w (the layout before is in %s)", m.To, err, s.backupPath(v))
		}
		if err := s.setVersion(m.To); err != nil {
			return err
		}
	}
	return nil
}

const backupPrefix = "backup-"

func (s Store) backupPath(v int) string { return s.path(backupPrefix + strconv.Itoa(v)) }

// backup copies the state directory to backup-<v>/ within it, replacing any
// older backup. Backups are never copied into a backup.
func (s Store) backup(v int) error {
	entries, err := os.ReadDir(s.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dst := s.backupPath(v)
	tmp := dst + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), backupPrefix) {
			continue
		}
		if err := copyTree(filepath.Join(s.Root, e.Name()), filepath.Join(tmp, e.Name())); err != nil {
			return err
		}
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), backupPrefix) {
			if err := os.RemoveAll(filepath.Join(s.Root, e.Name())); err != nil {
				return err
			}
		}
	}
	return os.Rename(tmp, dst)
}

func copyTree(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	case info.IsDir():
		if err := os.MkdirAll(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
