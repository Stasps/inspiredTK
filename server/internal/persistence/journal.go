package persistence

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// JournalRecord - запись журнала команд: команда, меняющая мир, с
// серверным временем, в которое она выполнена. Восстановление мира =
// снапшот + повтор записей с Seq больше snapshot.lastEventId по порядку.
// Seq - монотонный номер записи (event_id в save-structure.md), он же ключ
// идемпотентности: запись с Seq <= lastEventId уже в снапшоте и не
// повторяется.
type JournalRecord struct {
	Seq    int64          `json:"seq"`
	At     int64          `json:"at"`
	Player string         `json:"player"`
	Cmd    string         `json:"cmd"`
	Data   map[string]any `json:"data,omitempty"`
}

// DefaultJournalSyncInterval - как часто журнал сбрасывается на диск
// (fsync). Ответ игроку не ждёт диска: при падении теряется не больше
// этого интервала команд (решение в TODO.md, задача 2).
const DefaultJournalSyncInterval = time.Second

// Journal - append-only журнал команд (JSONL). Append вызывается из горутины
// симуляции и пишет строку в файл сразу (в кэш ОС), fsync делает отдельная
// горутина пачками.
type Journal struct {
	path    string
	f       *os.File
	lastSeq int64
	dirty   atomic.Bool
	stop    chan struct{}
	done    chan struct{}
	onError func(error)
	once    sync.Once
}

// OpenJournal открывает журнал на дозапись. Недописанная последняя строка
// (обрыв записи при падении) отрезается; битая строка в середине - ошибка.
// Parameters:
//   - path: путь файла журнала
//   - syncEvery: интервал fsync
//   - onError: куда сообщать об ошибке fsync (лог)
//
// Returns: журнал, номер последней записи в нём - LastSeq.
func OpenJournal(path string, syncEvery time.Duration, onError func(error)) (*Journal, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("open journal %s: %w", path, err)
	}
	var lastSeq int64
	validLen, err := ReadJournal(path, 0, func(r JournalRecord) error {
		lastSeq = r.Seq
		return nil
	})
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(path); err == nil && info.Size() > validLen {
		if err := os.Truncate(path, validLen); err != nil {
			return nil, fmt.Errorf("open journal %s: cut torn tail: %w", path, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open journal %s: %w", path, err)
	}
	j := &Journal{
		path:    path,
		f:       f,
		lastSeq: lastSeq,
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
		onError: onError,
	}
	go j.syncLoop(syncEvery)
	return j, nil
}

// LastSeq - номер последней записи журнала.
func (j *Journal) LastSeq() int64 {
	return j.lastSeq
}

// SkipTo продолжает нумерацию не раньше seq. Нужен, если снапшот новее
// журнала (хвост журнала потерян до fsync, а снапшот успел записаться):
// новые записи не должны получить номера, уже учтённые снапшотом.
func (j *Journal) SkipTo(seq int64) {
	if seq > j.lastSeq {
		j.lastSeq = seq
	}
}

// Append дописывает команду в журнал до её выполнения (write-ahead).
// Parameters:
//   - at: серверное время выполнения команды
//   - player: id игрока, от которого команда
//   - cmd: имя команды
//   - data: параметры команды как пришли от клиента
//
// Returns: номер записи.
func (j *Journal) Append(at int64, player, cmd string, data map[string]any) (int64, error) {
	rec := JournalRecord{Seq: j.lastSeq + 1, At: at, Player: player, Cmd: cmd, Data: data}
	line, err := json.Marshal(rec)
	if err != nil {
		return 0, fmt.Errorf("journal %s: encode %s: %w", j.path, cmd, err)
	}
	if _, err := j.f.Write(append(line, '\n')); err != nil {
		return 0, fmt.Errorf("journal %s: write %s: %w", j.path, cmd, err)
	}
	j.lastSeq = rec.Seq
	j.dirty.Store(true)
	return rec.Seq, nil
}

func (j *Journal) syncLoop(every time.Duration) {
	defer close(j.done)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			j.syncIfDirty()
		case <-j.stop:
			return
		}
	}
}

// syncIfDirty делает fsync, если с прошлого были записи. Паника не роняет
// сервер, а уходит в onError.
func (j *Journal) syncIfDirty() {
	defer func() {
		if r := recover(); r != nil && j.onError != nil {
			j.onError(fmt.Errorf("journal %s: sync panic: %v", j.path, r))
		}
	}()
	if !j.dirty.Swap(false) {
		return
	}
	if err := j.f.Sync(); err != nil && j.onError != nil {
		j.onError(fmt.Errorf("journal %s: sync: %w", j.path, err))
	}
}

// Close останавливает фоновый fsync, сбрасывает журнал на диск и закрывает
// файл.
func (j *Journal) Close() error {
	var err error
	j.once.Do(func() {
		close(j.stop)
		<-j.done
		if syncErr := j.f.Sync(); syncErr != nil {
			err = fmt.Errorf("journal %s: sync: %w", j.path, syncErr)
		}
		if closeErr := j.f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("journal %s: close: %w", j.path, closeErr)
		}
	})
	return err
}

// ReadJournal читает записи журнала по порядку и отдаёт fn те, чей номер
// больше afterSeq. Последняя строка без перевода строки - обрыв записи при
// падении: она не читается.
// Returns: длина целой части файла в байтах (до оборванной строки);
// ошибка - битая строка в середине, нарушенный порядок номеров или ошибка fn.
// Нет файла - пустой журнал.
func ReadJournal(path string, afterSeq int64, fn func(JournalRecord) error) (int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read journal %s: %w", path, err)
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var offset, prevSeq int64
	for lineNo := 1; ; lineNo++ {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// Пустой остаток - конец файла; непустой без '\n' - оборванная запись.
			return offset, nil
		}
		if err != nil {
			return offset, fmt.Errorf("read journal %s: %w", path, err)
		}
		var rec JournalRecord
		if err := json.Unmarshal(bytes.TrimSpace(line), &rec); err != nil {
			return offset, fmt.Errorf("read journal %s: line %d: %w", path, lineNo, err)
		}
		if rec.Seq <= prevSeq {
			return offset, fmt.Errorf("read journal %s: line %d: seq %d is not greater than previous %d", path, lineNo, rec.Seq, prevSeq)
		}
		prevSeq = rec.Seq
		offset += int64(len(line))
		if rec.Seq > afterSeq {
			if err := fn(rec); err != nil {
				return offset, err
			}
		}
	}
}
