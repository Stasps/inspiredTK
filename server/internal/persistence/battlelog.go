package persistence

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// BattleEvent - запись о бое в журнале боёв. EventID - id события
// планировщика о прибытии марша, которое привело к бою; он же ключ
// идемпотентности: при повторе журнала команд бой случается снова, но
// записывается один раз.
type BattleEvent struct {
	EventID        string `json:"eventId"`
	TimeUnix       int64  `json:"timeUnix"`
	Type           string `json:"type"` // всегда "battle"
	Mode           string `json:"mode"`
	MarchID        string `json:"marchId"`
	AttackerID     string `json:"attackerId"`
	DefenderID     string `json:"defenderId"`
	AttackerBefore int    `json:"attackerBefore"`
	DefenderBefore int    `json:"defenderBefore"`
	AttackerLosses int    `json:"attackerLosses"`
	DefenderLosses int    `json:"defenderLosses"`
	AttackerWon    bool   `json:"attackerWon"`
}

// EventLog - append-only журнал боёв (JSONL). Это не источник восстановления
// мира (им служит журнал команд), а история для отчётов: бои выводятся из
// команд повтором.
type EventLog struct {
	w      io.Writer
	closer io.Closer
	// seen - id событий, бои которых уже записаны.
	seen map[string]bool
}

// NewEventLog оборачивает произвольный writer (для тестов).
func NewEventLog(w io.Writer) *EventLog {
	return &EventLog{w: w, seen: make(map[string]bool)}
}

// OpenEventLog открывает файл журнала боёв на дозапись и запоминает уже
// записанные бои, чтобы повтор журнала команд их не продублировал.
func OpenEventLog(path string) (*EventLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("open event log %s: %w", path, err)
	}
	seen, err := readBattleIDs(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open event log %s: %w", path, err)
	}
	return &EventLog{w: f, closer: f, seen: seen}, nil
}

// readBattleIDs читает id записанных боёв. Битую строку (обрыв записи при
// падении) пропускает: журнал боёв - история, а не источник мира.
func readBattleIDs(path string) (map[string]bool, error) {
	seen := make(map[string]bool)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return seen, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open event log %s: %w", path, err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		var ev struct {
			EventID string `json:"eventId"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.EventID != "" {
			seen[ev.EventID] = true
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read event log %s: %w", path, err)
	}
	return seen, nil
}

// Empty сообщает, что в журнале нет ни одного боя.
func (l *EventLog) Empty() bool {
	return len(l.seen) == 0
}

// LogBattle добавляет запись о бое одной JSON-строкой; бой с уже записанным
// EventID пропускается.
func (l *EventLog) LogBattle(ev BattleEvent) error {
	if l.seen[ev.EventID] {
		return nil
	}
	ev.Type = "battle"
	data, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("log battle: %w", err)
	}
	if _, err := l.w.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("log battle: %w", err)
	}
	l.seen[ev.EventID] = true
	return nil
}

// Close закрывает файл журнала, если он был открыт через OpenEventLog.
func (l *EventLog) Close() error {
	if l.closer == nil {
		return nil
	}
	return l.closer.Close()
}
