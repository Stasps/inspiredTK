package persistence_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inspiredtk/server/internal/persistence"
)

// readAll читает записи журнала после afterSeq.
func readAll(t *testing.T, path string, afterSeq int64) []persistence.JournalRecord {
	t.Helper()
	var recs []persistence.JournalRecord
	if _, err := persistence.ReadJournal(path, afterSeq, func(r persistence.JournalRecord) error {
		recs = append(recs, r)
		return nil
	}); err != nil {
		t.Fatalf("read journal: %v", err)
	}
	return recs
}

func openJournal(t *testing.T, path string) *persistence.Journal {
	t.Helper()
	j, err := persistence.OpenJournal(path, time.Hour, func(err error) { t.Errorf("journal: %v", err) })
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	return j
}

func TestJournalAppendReopenContinues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	j := openJournal(t, path)
	if _, err := j.Append(100, "alice", "upgrade_building", "c1", map[string]any{"building": "hq", "settlementId": "s1"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := j.Append(105, "bob", "skip_time", "c2", map[string]any{"seconds": float64(60)}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	j = openJournal(t, path)
	defer j.Close()
	if j.LastSeq() != 2 {
		t.Fatalf("last seq after reopen: %d", j.LastSeq())
	}
	if seq, err := j.Append(110, "alice", "finish_now", "", nil); err != nil || seq != 3 {
		t.Fatalf("append after reopen: seq %d, err %v", seq, err)
	}
	recs := readAll(t, path, 1)
	if len(recs) != 2 || recs[0].Seq != 2 || recs[1].Seq != 3 {
		t.Fatalf("records after seq 1: %+v", recs)
	}
	// Числа данных после JSON - float64, как у команды от клиента.
	if recs[0].At != 105 || recs[0].Player != "bob" || recs[0].CmdID != "c2" || recs[0].Data["seconds"] != float64(60) {
		t.Fatalf("record content: %+v", recs[0])
	}
	if recs[1].CmdID != "" {
		t.Fatalf("empty cmd_id should stay empty, got %q", recs[1].CmdID)
	}
	// Проверяем omitempty для пустого cmd_id.
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(path), "journal.000000000001.jsonl"))
	if err != nil {
		t.Fatalf("read segment: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 lines, got %d", len(lines))
	}
	if !strings.Contains(lines[0], `"cmd_id":"c1"`) {
		t.Fatalf("line 1 missing cmd_id: %s", lines[0])
	}
	if strings.Contains(lines[2], `"cmd_id"`) {
		t.Fatalf("line 3 must omit empty cmd_id: %s", lines[2])
	}
}

// Обрыв записи при падении: недописанная последняя строка отрезается, новые
// записи идут с правильной строки.
func TestJournalCutsTornTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	line, _ := json.Marshal(persistence.JournalRecord{Seq: 1, At: 100, Player: "alice", Cmd: "finish_now"})
	if err := os.WriteFile(path, append(append(line, '\n'), []byte(`{"seq":2,"at":1`)...), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	j := openJournal(t, path)
	if j.LastSeq() != 1 {
		t.Fatalf("last seq: %d", j.LastSeq())
	}
	if _, err := j.Append(101, "alice", "finish_now", "", nil); err != nil {
		t.Fatalf("append: %v", err)
	}
	j.Close()
	recs := readAll(t, path, 0)
	if len(recs) != 2 || recs[1].Seq != 2 || recs[1].At != 101 {
		t.Fatalf("records: %+v", recs)
	}
}

// Битая строка в середине - не обрыв, а порча: журнал не открывается.
func TestJournalRejectsCorruptMiddle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	content := `{"seq":1,"at":100,"player":"a","cmd":"finish_now"}` + "\n" + "garbage\n" +
		`{"seq":3,"at":102,"player":"a","cmd":"finish_now"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := persistence.OpenJournal(path, time.Hour, nil)
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("want error at line 2, got %v", err)
	}
}

// Снапшот новее журнала (хвост журнала не успел на диск): нумерация
// продолжается после номера снапшота.
func TestJournalSkipTo(t *testing.T) {
	j := openJournal(t, filepath.Join(t.TempDir(), "journal.jsonl"))
	defer j.Close()
	j.SkipTo(40)
	j.SkipTo(10)
	if seq, err := j.Append(1, "a", "finish_now", "", nil); err != nil || seq != 41 {
		t.Fatalf("seq after SkipTo: %d, %v", seq, err)
	}
}

func TestEventLogSkipsBattlesAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	l, err := persistence.OpenEventLog(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if !l.Empty() {
		t.Fatal("new battle log is not empty")
	}
	if err := l.LogBattle(persistence.BattleEvent{EventID: "e5"}); err != nil {
		t.Fatalf("log: %v", err)
	}
	l.Close()

	l, err = persistence.OpenEventLog(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := l.LogBattle(persistence.BattleEvent{EventID: "e5"}); err != nil {
		t.Fatalf("log: %v", err)
	}
	if err := l.LogBattle(persistence.BattleEvent{EventID: "e6"}); err != nil {
		t.Fatalf("log: %v", err)
	}
	l.Close()
	data, _ := os.ReadFile(path)
	if n := strings.Count(string(data), "\n"); n != 2 {
		t.Fatalf("want 2 battles, got %d lines:\n%s", n, data)
	}
}

func journalFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "journal") && strings.HasSuffix(e.Name(), ".jsonl") {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestJournalRotateAndReadAcrossSegments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	j := openJournal(t, path)

	// Ротация пустого сегмента не должна создавать лишний файл.
	if err := j.Rotate(); err != nil {
		t.Fatalf("empty rotate: %v", err)
	}
	if got := journalFiles(t, dir); len(got) != 1 {
		t.Fatalf("want 1 segment after empty rotate, got %v", got)
	}

	if _, err := j.Append(100, "a", "finish_now", "", nil); err != nil {
		t.Fatalf("append 1: %v", err)
	}
	if _, err := j.Append(101, "a", "finish_now", "", nil); err != nil {
		t.Fatalf("append 2: %v", err)
	}
	if err := j.Rotate(); err != nil {
		t.Fatalf("rotate 1: %v", err)
	}
	// Повторная ротация пустого сегмента - no-op.
	if err := j.Rotate(); err != nil {
		t.Fatalf("rotate 1 noop: %v", err)
	}
	if got := journalFiles(t, dir); len(got) != 2 {
		t.Fatalf("want 2 segments, got %v", got)
	}

	if _, err := j.Append(102, "b", "finish_now", "", nil); err != nil {
		t.Fatalf("append 3: %v", err)
	}
	if err := j.Rotate(); err != nil {
		t.Fatalf("rotate 2: %v", err)
	}
	if _, err := j.Append(103, "c", "finish_now", "", nil); err != nil {
		t.Fatalf("append 4: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	recs := readAll(t, path, 0)
	if len(recs) != 4 || recs[0].Seq != 1 || recs[3].Seq != 4 {
		t.Fatalf("read all across segments: %+v", recs)
	}
	tail := readAll(t, path, 2)
	if len(tail) != 2 || tail[0].Seq != 3 || tail[1].Seq != 4 {
		t.Fatalf("read after seq 2: %+v", tail)
	}

	j = openJournal(t, path)
	defer j.Close()
	if j.LastSeq() != 4 {
		t.Fatalf("last seq after reopen: %d", j.LastSeq())
	}
	if seq, err := j.Append(104, "c", "finish_now", "", nil); err != nil || seq != 5 {
		t.Fatalf("append after reopen: seq %d, err %v", seq, err)
	}
}

func TestJournalReopenAfterEmptyRotatedSegment(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	j := openJournal(t, path)
	if _, err := j.Append(100, "a", "finish_now", "", nil); err != nil {
		t.Fatalf("append 1: %v", err)
	}
	if _, err := j.Append(101, "a", "finish_now", "", nil); err != nil {
		t.Fatalf("append 2: %v", err)
	}
	if err := j.Rotate(); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	j = openJournal(t, path)
	defer j.Close()
	if j.LastSeq() != 2 {
		t.Fatalf("last seq after reopen with empty tail segment: %d, want 2", j.LastSeq())
	}
	if seq, err := j.Append(102, "a", "finish_now", "", nil); err != nil || seq != 3 {
		t.Fatalf("append after reopen: seq %d, err %v", seq, err)
	}
}

func TestJournalPruneKeepsOldestBackupTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	j := openJournal(t, path)

	// Сегмент 1: seq 1..2
	for i := int64(1); i <= 2; i++ {
		if _, err := j.Append(100+i, "a", "finish_now", "", nil); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	if err := j.Rotate(); err != nil {
		t.Fatalf("rotate 1: %v", err)
	}
	// Сегмент 2: seq 3..4
	for i := int64(3); i <= 4; i++ {
		if _, err := j.Append(100+i, "a", "finish_now", "", nil); err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
	}
	if err := j.Rotate(); err != nil {
		t.Fatalf("rotate 2: %v", err)
	}
	// Сегмент 3 (активный): seq 5
	if _, err := j.Append(105, "a", "finish_now", "", nil); err != nil {
		t.Fatalf("append 5: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// upToSeq = 2: сегмент 1 (1..2) удаляется, сегменты 2 (3..4) и 3 (5) остаются.
	removed, err := persistence.PruneJournal(path, 2)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d segments, want 1", removed)
	}
	files := journalFiles(t, dir)
	if len(files) != 2 {
		t.Fatalf("remaining segments: %v, want 2", files)
	}
	recs := readAll(t, path, 2)
	if len(recs) != 3 || recs[0].Seq != 3 || recs[2].Seq != 5 {
		t.Fatalf("records after prune(2): %+v", recs)
	}

	// upToSeq = 100: сегмент 2 удаляется, но активный сегмент 3 остаётся.
	removed, err = persistence.PruneJournal(path, 100)
	if err != nil {
		t.Fatalf("prune 100: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d segments on prune(100), want 1", removed)
	}
	if files := journalFiles(t, dir); len(files) != 1 {
		t.Fatalf("active segment must stay, got %v", files)
	}
}

func TestJournalLegacyFileCompatibility(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal.jsonl")
	line, _ := json.Marshal(persistence.JournalRecord{Seq: 1, At: 100, Player: "alice", Cmd: "finish_now"})
	if err := os.WriteFile(path, append(line, '\n'), 0o644); err != nil {
		t.Fatalf("write legacy: %v", err)
	}

	j := openJournal(t, path)
	if j.LastSeq() != 1 {
		t.Fatalf("last seq from legacy: %d, want 1", j.LastSeq())
	}
	if _, err := j.Append(101, "alice", "finish_now", "", nil); err != nil {
		t.Fatalf("append to legacy: %v", err)
	}
	if err := j.Rotate(); err != nil {
		t.Fatalf("rotate from legacy: %v", err)
	}
	if _, err := j.Append(102, "bob", "finish_now", "legacy-c2", nil); err != nil {
		t.Fatalf("append to numbered segment: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	recs := readAll(t, path, 0)
	if len(recs) != 3 || recs[0].Seq != 1 || recs[2].Seq != 3 {
		t.Fatalf("records across legacy + segment: %+v", recs)
	}
	if recs[0].CmdID != "" || recs[1].CmdID != "" || recs[2].CmdID != "legacy-c2" {
		t.Fatalf("unexpected cmd_ids across legacy + segment: %+v", recs)
	}
	removed, err := persistence.PruneJournal(path, 2)
	if err != nil {
		t.Fatalf("prune legacy: %v", err)
	}
	if removed != 1 {
		t.Fatalf("removed %d, want 1", removed)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy file should be pruned, err: %v", err)
	}
}
