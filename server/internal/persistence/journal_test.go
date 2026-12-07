package persistence_test

import (
	"encoding/json"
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
	if _, err := j.Append(100, "alice", "upgrade_building", map[string]any{"building": "main", "settlementId": "v1"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if _, err := j.Append(105, "bob", "skip_time", map[string]any{"seconds": float64(60)}); err != nil {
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
	if seq, err := j.Append(110, "alice", "finish_now", nil); err != nil || seq != 3 {
		t.Fatalf("append after reopen: seq %d, err %v", seq, err)
	}
	recs := readAll(t, path, 1)
	if len(recs) != 2 || recs[0].Seq != 2 || recs[1].Seq != 3 {
		t.Fatalf("records after seq 1: %+v", recs)
	}
	// Числа данных после JSON - float64, как у команды от клиента.
	if recs[0].At != 105 || recs[0].Player != "bob" || recs[0].Data["seconds"] != float64(60) {
		t.Fatalf("record content: %+v", recs[0])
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
	if _, err := j.Append(101, "alice", "finish_now", nil); err != nil {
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
	if seq, err := j.Append(1, "a", "finish_now", nil); err != nil || seq != 41 {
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
