package persistence_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"inspiredtk/server/internal/persistence"
)

func encodeAt(t *testing.T, serverTime int64) []byte {
	t.Helper()
	data, err := persistence.EncodeSnapshot(persistence.NewSnapshot(testWorld(), serverTime, serverTime, "h"))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return data
}

func loadTime(t *testing.T, path string) int64 {
	t.Helper()
	s, from, _, err := persistence.LoadSnapshot(path)
	if err != nil || s == nil {
		t.Fatalf("load %s: %v", path, err)
	}
	if from != path {
		t.Fatalf("loaded from %s, want %s", from, path)
	}
	return s.ServerTimeUnix
}

// Каждая запись сдвигает прошлые копии; хранится SnapshotBackups копий.
func TestSnapshotBackupsRotate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")
	for i := int64(1); i <= 5; i++ {
		if err := persistence.WriteSnapshotFile(path, encodeAt(t, i)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if got := loadTime(t, path); got != 5 {
		t.Fatalf("current snapshot time %d, want 5", got)
	}
	for n := 1; n <= persistence.SnapshotBackups; n++ {
		backup := filepath.Join(dir, fmt.Sprintf("snapshot.%d.json", n))
		if got := loadTime(t, backup); got != int64(5-n) {
			t.Fatalf("backup %d time %d, want %d", n, got, 5-n)
		}
	}
	extra := filepath.Join(dir, fmt.Sprintf("snapshot.%d.json", persistence.SnapshotBackups+1))
	if _, err := os.Stat(extra); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("extra backup exists: %v", err)
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("temp file left: %v", err)
	}
}

// Текущий снапшот испорчен или пропал - берётся самая свежая копия.
func TestLoadSnapshotFallsBackToBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.json")
	for i := int64(1); i <= 2; i++ {
		if err := persistence.WriteSnapshotFile(path, encodeAt(t, i)); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	if err := os.WriteFile(path, []byte(`{"version": 2, "wor`), 0o644); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	s, from, skipped, err := persistence.LoadSnapshot(path)
	if err != nil || s == nil || s.ServerTimeUnix != 1 || len(skipped) != 1 {
		t.Fatalf("fallback: snapshot %v, from %s, skipped %v, err %v", s, from, skipped, err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatalf("remove: %v", err)
	}
	s, _, skipped, err = persistence.LoadSnapshot(path)
	if err != nil || s == nil || s.ServerTimeUnix != 1 || len(skipped) != 0 {
		t.Fatalf("missing current: snapshot %v, skipped %v, err %v", s, skipped, err)
	}
}

// Close дожидается записи последнего поставленного снапшота.
func TestSnapshotWriterWritesLatestOnClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.json")
	w := persistence.NewSnapshotWriter(path, func(err error) { t.Errorf("writer: %v", err) })
	for i := int64(1); i <= 20; i++ {
		w.Save(encodeAt(t, i))
	}
	w.Close()
	if got := loadTime(t, path); got != 20 {
		t.Fatalf("snapshot time after close %d, want 20", got)
	}
	w.Save(encodeAt(t, 21)) // после Close игнорируется, не паникует
	w.Close()
}
