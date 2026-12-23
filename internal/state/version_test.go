package state

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readFile(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func version(t *testing.T, s Store) int {
	t.Helper()
	v, err := s.Version()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// steps returns migrations to 1..n that log each run to ran, and check the
// version the one before wrote.
func steps(t *testing.T, n int, ran *[]int) []Migration {
	var ms []Migration
	for i := 1; i <= n; i++ {
		ms = append(ms, Migration{To: i, Run: func(s Store) error {
			if got := version(t, s); got != i-1 {
				t.Errorf("migration to %d ran on version %d", i, got)
			}
			*ran = append(*ran, i)
			return nil
		}})
	}
	return ms
}

func TestPrepareWritesVersionToFreshState(t *testing.T) {
	s := Store{Root: t.TempDir()}
	if err := s.migrate(nil); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, s.versionPath()); got != "0\n" {
		t.Fatalf("version file = %q", got)
	}
	if _, err := os.Stat(s.backupPath(0)); err == nil {
		t.Fatal("backed up state that needed no migration")
	}
}

func TestMigratesForwardWithBackup(t *testing.T) {
	s := Store{Root: t.TempDir()}
	writeFile(t, s.path("prs", "repo", "w1.json"), `{"name":"w1"}`)
	var ran []int
	if err := s.migrate(steps(t, 2, &ran)); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 2 || ran[0] != 1 || ran[1] != 2 {
		t.Fatalf("ran %v, want [1 2]", ran)
	}
	if got := version(t, s); got != 2 {
		t.Fatalf("version = %d, want 2", got)
	}
	if got := readFile(t, filepath.Join(s.backupPath(0), "prs", "repo", "w1.json")); got != `{"name":"w1"}` {
		t.Fatalf("backup holds %q", got)
	}
	if _, err := os.Stat(filepath.Join(s.backupPath(0), "version")); err == nil {
		t.Fatal("backup of unversioned state has a version file")
	}

	ran = nil
	if err := s.migrate(steps(t, 2, &ran)); err != nil || len(ran) != 0 {
		t.Fatalf("second start ran %v, %v; want nothing", ran, err)
	}
}

func TestMigratesOnlyNewerStepsAndReplacesBackup(t *testing.T) {
	s := Store{Root: t.TempDir()}
	writeFile(t, s.versionPath(), "1\n")
	writeFile(t, filepath.Join(s.backupPath(0), "old.json"), "{}")
	var ran []int
	if err := s.migrate(steps(t, 3, &ran)); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 2 || ran[0] != 2 || ran[1] != 3 {
		t.Fatalf("ran %v, want [2 3]", ran)
	}
	if _, err := os.Stat(s.backupPath(0)); err == nil {
		t.Fatal("older backup kept")
	}
	if got := readFile(t, filepath.Join(s.backupPath(1), "version")); got != "1\n" {
		t.Fatalf("backup version = %q, want 1", got)
	}
	if _, err := os.Stat(filepath.Join(s.backupPath(1), "backup-0")); err == nil {
		t.Fatal("older backup copied into the new one")
	}
}

func TestRefusesNewerLayout(t *testing.T) {
	s := Store{Root: t.TempDir()}
	writeFile(t, s.versionPath(), "5\n")
	var ran []int
	err := s.migrate(steps(t, 2, &ran))
	var newer NewerError
	if !errors.As(err, &newer) || newer.Found != 5 || newer.Mine != 2 {
		t.Fatalf("err = %v, want NewerError 5 > 2", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "5") || !strings.Contains(msg, "2") || !strings.Contains(msg, "run the newer remit") {
		t.Fatalf("message %q doesn't name both versions and the fix", msg)
	}
	if len(ran) != 0 || version(t, s) != 5 {
		t.Fatalf("refused state changed: ran %v, version %d", ran, version(t, s))
	}
}

func TestFailedMigrationKeepsLastVersion(t *testing.T) {
	s := Store{Root: t.TempDir()}
	var ran []int
	ms := steps(t, 1, &ran)
	ms = append(ms, Migration{To: 2, Run: func(Store) error { return errors.New("boom") }})
	err := s.migrate(ms)
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), s.backupPath(0)) {
		t.Fatalf("err = %v, want the failure and the backup's path", err)
	}
	if got := version(t, s); got != 1 {
		t.Fatalf("version = %d, want 1 (the last migration that finished)", got)
	}
}

func TestMigrationWaitsForMigrateLock(t *testing.T) {
	s := Store{Root: t.TempDir()}
	unlock, err := s.Lock("migrate")
	if err != nil {
		t.Fatal(err)
	}
	var ran []int
	done := make(chan error)
	go func() { done <- s.migrate(steps(t, 1, &ran)) }()
	select {
	case err := <-done:
		t.Fatalf("migrated while another holds the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	// The holder migrated meanwhile, so the waiter has nothing left to do.
	if err := s.setVersion(1); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(ran) != 0 {
		t.Fatalf("ran %v after another process migrated", ran)
	}
}
