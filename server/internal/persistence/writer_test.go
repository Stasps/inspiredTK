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

// После нескольких циклов снапшот+ротация старые сегменты журнала, целиком
// учтённые самой старой копией (snapshot.3.json), удаляются, а хвост после
// неё и активный сегмент остаются на диске.
func TestSnapshotWriterPrunesOldJournalSegments(t *testing.T) {
	dir := t.TempDir()
	snapPath := filepath.Join(dir, "snapshot.json")
	journalPath := filepath.Join(dir, "journal.jsonl")

	j := openJournal(t, journalPath)
	defer j.Close()

	wrote := make(chan struct{}, 1)
	w := persistence.NewSnapshotWriter(snapPath, func(err error) { t.Errorf("writer: %v", err) })
	w.SetAfterWrite(func() error {
		defer func() { wrote <- struct{}{} }()
		minSeq, ok := persistence.OldestSnapshotEventID(snapPath)
		if !ok {
			return nil
		}
		_, err := persistence.PruneJournal(journalPath, minSeq)
		return err
	})

	// 6 циклов по 2 команды на снапшот:
	// snap 1: lastEventId=2  (seg 1: 1..2)
	// snap 2: lastEventId=4  (seg 2: 3..4)
	// snap 3: lastEventId=6  (seg 3: 5..6)
	// snap 4: lastEventId=8  (seg 4: 7..8)
	// snap 5: lastEventId=10 (seg 5: 9..10)
	// snap 6: lastEventId=12 (seg 6: 11..12)
	// После snap 6 на диске хранятся snap 6 (current), 5 (.1), 4 (.2), 3 (.3).
	// Минимальный lastEventId = 6 -> сегменты 1..3 (1..6) должны быть удалены,
	// сегменты 4..6 (7..12) и активный сегмент (13+) остаются.
	for cycle := 1; cycle <= 6; cycle++ {
		if _, err := j.Append(int64(cycle*10), "a", "finish_now", "", nil); err != nil {
			t.Fatalf("append a %d: %v", cycle, err)
		}
		if _, err := j.Append(int64(cycle*10+1), "a", "finish_now", "", nil); err != nil {
			t.Fatalf("append b %d: %v", cycle, err)
		}
		seq := j.LastSeq()
		if err := j.Rotate(); err != nil {
			t.Fatalf("rotate %d: %v", cycle, err)
		}
		w.Save(encodeAt(t, seq))
		<-wrote
	}
	w.Close()

	minSeq, ok := persistence.OldestSnapshotEventID(snapPath)
	if !ok || minSeq != 6 {
		t.Fatalf("oldest snapshot event id: (%d, %v), want (6, true)", minSeq, ok)
	}
	// После snap 6 остались сегменты: 7..8, 9..10, 11..12 и пустой активный 13+.
	files := journalFiles(t, dir)
	if len(files) != 4 {
		t.Fatalf("want 4 remaining journal segments, got %v", files)
	}
	recs := readAll(t, journalPath, minSeq)
	if len(recs) != 6 || recs[0].Seq != 7 || recs[5].Seq != 12 {
		t.Fatalf("records after oldest backup seq 6: %+v", recs)
	}
}

func encodeAtHash(t *testing.T, serverTime, lastEventID int64, configHash string) []byte {
	t.Helper()
	data, err := persistence.EncodeSnapshot(persistence.NewSnapshot(testWorld(), serverTime, lastEventID, configHash))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return data
}

func TestLoadOldestSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "snapshot.json")

	// Нет копий - (nil, "").
	if s, from := persistence.LoadOldestSnapshot(path, 10, "h"); s != nil || from != "" {
		t.Fatalf("no backups: got (%v, %q), want (nil, \"\")", s, from)
	}

	// Записываем 4 снапшота: current=40 (h), .1=30 (h), .2=20 (h), .3=10 (old-h).
	writes := []struct {
		seq  int64
		hash string
	}{
		{10, "old-h"},
		{20, "h"},
		{30, "h"},
		{40, "h"},
	}
	for i, wr := range writes {
		if err := persistence.WriteSnapshotFile(path, encodeAtHash(t, int64(i+1), wr.seq, wr.hash)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}

	// С фильтром по "h": .3 пропускается (чужой configHash), возвращается .2 (seq=20).
	s, from := persistence.LoadOldestSnapshot(path, 40, "h")
	if s == nil || s.LastEventID != 20 || from != filepath.Join(dir, "snapshot.2.json") {
		t.Fatalf("filtered oldest: got (%v, %q), want seq=20 from snapshot.2.json", s, from)
	}

	// Без фильтра (configHash == ""): возвращается .3 (seq=10).
	s, from = persistence.LoadOldestSnapshot(path, 40, "")
	if s == nil || s.LastEventID != 10 || from != filepath.Join(dir, "snapshot.3.json") {
		t.Fatalf("unfiltered oldest: got (%v, %q), want seq=10 from snapshot.3.json", s, from)
	}

	// Если LastEventID всех копий >= beforeEventID: (nil, "").
	if s, from := persistence.LoadOldestSnapshot(path, 10, ""); s != nil || from != "" {
		t.Fatalf("beforeEventID too low: got (%v, %q), want (nil, \"\")", s, from)
	}

	// Битая .3 копия пропускается.
	if err := os.WriteFile(filepath.Join(dir, "snapshot.3.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatalf("corrupt .3: %v", err)
	}
	s, from = persistence.LoadOldestSnapshot(path, 40, "")
	if s == nil || s.LastEventID != 20 || from != filepath.Join(dir, "snapshot.2.json") {
		t.Fatalf("skip corrupt .3: got (%v, %q), want seq=20 from snapshot.2.json", s, from)
	}
}
