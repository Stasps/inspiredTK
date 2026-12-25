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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// JournalRecord - запись журнала команд: команда, меняющая мир, с
// серверным временем, в которое она выполнена. Восстановление мира =
// снапшот + повтор записей с Seq больше snapshot.lastEventId по порядку.
// Seq - монотонный номер записи (event_id в save-structure.md): запись с
// Seq <= lastEventId уже в снапшоте и не повторяется. CmdID - ключ
// идемпотентности команды клиента (idempotency_key в save-structure.md);
// у служебных записей вроде join_player поле пустое.
type JournalRecord struct {
	Seq    int64          `json:"seq"`
	At     int64          `json:"at"`
	Player string         `json:"player"`
	Cmd    string         `json:"cmd"`
	CmdID  string         `json:"cmd_id,omitempty"`
	Data   map[string]any `json:"data,omitempty"`
}

// DefaultJournalSyncInterval - как часто журнал сбрасывается на диск
// (fsync). Ответ игроку не ждёт диска: при падении теряется не больше
// этого интервала команд (решение в TODO.md, задача 2).
const DefaultJournalSyncInterval = time.Second

// journalSegment - один файл сегментированного журнала команд.
// Имя: <stem>.<startSeq>.jsonl (например journal.000000000001.jsonl).
// Legacy-файл <stem>.jsonl (до сегментации) имеет startSeq == 0 и legacy == true.
type journalSegment struct {
	path     string
	startSeq int64
	legacy   bool
}

// segmentPath возвращает путь сегмента журнала для указанного начального seq.
func segmentPath(basePath string, startSeq int64) string {
	ext := filepath.Ext(basePath)
	stem := strings.TrimSuffix(basePath, ext)
	return fmt.Sprintf("%s.%012d%s", stem, startSeq, ext)
}

// listJournalSegments находит все сегменты журнала рядом с basePath,
// включая старый однофайловый журнал basePath, и сортирует их по startSeq.
func listJournalSegments(basePath string) ([]journalSegment, error) {
	dir := filepath.Dir(basePath)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list journal segments in %s: %w", dir, err)
	}
	base := filepath.Base(basePath)
	ext := filepath.Ext(base)
	prefix := strings.TrimSuffix(base, ext) + "."

	var segs []journalSegment
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == base {
			segs = append(segs, journalSegment{
				path:     filepath.Join(dir, name),
				startSeq: 0,
				legacy:   true,
			})
			continue
		}
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ext) {
			continue
		}
		mid := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ext)
		if mid == "" || !isDigits(mid) {
			continue
		}
		startSeq, err := strconv.ParseInt(mid, 10, 64)
		if err != nil || startSeq < 0 {
			continue
		}
		segs = append(segs, journalSegment{
			path:     filepath.Join(dir, name),
			startSeq: startSeq,
		})
	}
	sort.Slice(segs, func(i, j int) bool {
		if segs[i].startSeq != segs[j].startSeq {
			return segs[i].startSeq < segs[j].startSeq
		}
		return segs[i].legacy && !segs[j].legacy
	})
	return segs, nil
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Journal - append-only сегментированный журнал команд (JSONL). Append и
// Rotate вызываются из горутины симуляции: Append пишет строку в текущий
// сегмент (в кэш ОС), fsync делает отдельная горутина пачками.
type Journal struct {
	path          string
	fileMu        sync.RWMutex
	f             *os.File
	segPath       string
	segHasRecords bool
	lastSeq       int64
	dirty         atomic.Bool
	stop          chan struct{}
	done          chan struct{}
	onError       func(error)
	once          sync.Once
}

// OpenJournal открывает последний сегмент журнала на дозапись. Недописанная
// последняя строка (обрыв записи при падении) отрезается; битая строка в
// середине - ошибка.
// Parameters:
//   - path: базовый путь файла журнала (рядом создаются сегменты)
//   - syncEvery: интервал fsync
//   - onError: куда сообщать об ошибке fsync (лог)
//
// Returns: журнал, номер последней записи в нём - LastSeq.
func OpenJournal(path string, syncEvery time.Duration, onError func(error)) (*Journal, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("open journal %s: %w", path, err)
	}
	segs, err := listJournalSegments(path)
	if err != nil {
		return nil, err
	}

	var (
		segPath       string
		lastSeq       int64
		segHasRecords bool
	)
	if len(segs) == 0 {
		segPath = segmentPath(path, 1)
	} else {
		lastSeg := segs[len(segs)-1]
		validLen, fileLastSeq, count, err := readJournalFile(lastSeg.path, 0, 0, nil)
		if err != nil {
			return nil, err
		}
		if info, err := os.Stat(lastSeg.path); err == nil && info.Size() > validLen {
			if err := os.Truncate(lastSeg.path, validLen); err != nil {
				return nil, fmt.Errorf("open journal %s: cut torn tail: %w", lastSeg.path, err)
			}
		}
		segPath = lastSeg.path
		segHasRecords = count > 0
		lastSeq = fileLastSeq
		// Если последний сегмент пуст (например, крах сразу после Rotate),
		// восстанавливаем lastSeq из ближайшего непустого предыдущего.
		for i := len(segs) - 2; count == 0 && i >= 0; i-- {
			_, prevLastSeq, prevCount, err := readJournalFile(segs[i].path, 0, 0, nil)
			if err != nil {
				return nil, err
			}
			if prevCount > 0 {
				lastSeq = prevLastSeq
				count = prevCount
			}
		}
	}

	f, err := os.OpenFile(segPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open journal %s: %w", segPath, err)
	}
	j := &Journal{
		path:          path,
		f:             f,
		segPath:       segPath,
		segHasRecords: segHasRecords,
		lastSeq:       lastSeq,
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
		onError:       onError,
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

// Append дописывает команду в текущий сегмент журнала до её выполнения
// (write-ahead).
// Parameters:
//   - at: серверное время выполнения команды
//   - player: id игрока, от которого команда
//   - cmd: имя команды
//   - cmdID: ключ идемпотентности команды клиента ("" для служебных записей)
//   - data: параметры команды как пришли от клиента
//
// Returns: номер записи.
func (j *Journal) Append(at int64, player, cmd, cmdID string, data map[string]any) (int64, error) {
	rec := JournalRecord{Seq: j.lastSeq + 1, At: at, Player: player, Cmd: cmd, CmdID: cmdID, Data: data}
	line, err := json.Marshal(rec)
	if err != nil {
		return 0, fmt.Errorf("journal %s: encode %s: %w", j.segPath, cmd, err)
	}
	j.fileMu.RLock()
	_, err = j.f.Write(append(line, '\n'))
	j.fileMu.RUnlock()
	if err != nil {
		return 0, fmt.Errorf("journal %s: write %s: %w", j.segPath, cmd, err)
	}
	j.lastSeq = rec.Seq
	j.segHasRecords = true
	j.dirty.Store(true)
	return rec.Seq, nil
}

// Rotate закрывает текущий сегмент (с fsync) и открывает новый, начиная с
// lastSeq+1. Если в текущем сегменте ещё нет записей, ничего не делает,
// чтобы при простое не плодить пустые файлы.
func (j *Journal) Rotate() error {
	if !j.segHasRecords {
		return nil
	}
	nextStart := j.lastSeq + 1
	newPath := segmentPath(j.path, nextStart)
	newF, err := os.OpenFile(newPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("journal rotate %s: %w", newPath, err)
	}
	j.fileMu.Lock()
	oldF := j.f
	oldPath := j.segPath
	j.f = newF
	j.segPath = newPath
	j.segHasRecords = false
	j.dirty.Store(false)
	j.fileMu.Unlock()

	var syncErr error
	if err := oldF.Sync(); err != nil {
		syncErr = fmt.Errorf("journal rotate %s: sync: %w", oldPath, err)
	}
	if err := oldF.Close(); err != nil && syncErr == nil {
		syncErr = fmt.Errorf("journal rotate %s: close: %w", oldPath, err)
	}
	return syncErr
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
			j.onError(fmt.Errorf("journal %s: sync panic: %v", j.segPath, r))
		}
	}()
	if !j.dirty.Swap(false) {
		return
	}
	j.fileMu.RLock()
	err := j.f.Sync()
	path := j.segPath
	j.fileMu.RUnlock()
	if err != nil && j.onError != nil {
		j.onError(fmt.Errorf("journal %s: sync: %w", path, err))
	}
}

// Close останавливает фоновый fsync, сбрасывает журнал на диск и закрывает
// файл.
func (j *Journal) Close() error {
	var err error
	j.once.Do(func() {
		close(j.stop)
		<-j.done
		j.fileMu.Lock()
		defer j.fileMu.Unlock()
		if syncErr := j.f.Sync(); syncErr != nil {
			err = fmt.Errorf("journal %s: sync: %w", j.segPath, syncErr)
		}
		if closeErr := j.f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("journal %s: close: %w", j.segPath, closeErr)
		}
	})
	return err
}

// ReadJournal читает записи всех сегментов журнала по порядку и отдаёт fn
// те, чей номер больше afterSeq. Сегменты, целиком лежащие до afterSeq,
// пропускаются без открытия. Последняя строка сегмента без перевода строки -
// обрыв записи при падении: она не читается.
// Returns: суммарная длина прочитанных целых частей в байтах;
// ошибка - битая строка в середине, нарушенный порядок номеров или ошибка fn.
// Нет файлов - пустой журнал.
func ReadJournal(path string, afterSeq int64, fn func(JournalRecord) error) (int64, error) {
	segs, err := listJournalSegments(path)
	if err != nil {
		return 0, err
	}
	var totalBytes, prevSeq int64
	for i, seg := range segs {
		// Все записи сегмента seg имеют seq < segs[i+1].startSeq.
		if i+1 < len(segs) && segs[i+1].startSeq-1 <= afterSeq {
			continue
		}
		validLen, lastSeq, _, err := readJournalFile(seg.path, afterSeq, prevSeq, fn)
		totalBytes += validLen
		prevSeq = lastSeq
		if err != nil {
			return totalBytes, err
		}
	}
	return totalBytes, nil
}

// readJournalFile читает один файл сегмента журнала, проверяя монотонность
// seq относительно prevSeq, и отдаёт fn записи с seq > afterSeq.
func readJournalFile(path string, afterSeq, prevSeq int64, fn func(JournalRecord) error) (int64, int64, int, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, prevSeq, 0, nil
	}
	if err != nil {
		return 0, prevSeq, 0, fmt.Errorf("read journal %s: %w", path, err)
	}
	defer f.Close()
	r := bufio.NewReader(f)
	var offset int64
	var count int
	for lineNo := 1; ; lineNo++ {
		line, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// Пустой остаток - конец файла; непустой без '\n' - оборванная запись.
			return offset, prevSeq, count, nil
		}
		if err != nil {
			return offset, prevSeq, count, fmt.Errorf("read journal %s: %w", path, err)
		}
		var rec JournalRecord
		if err := json.Unmarshal(bytes.TrimSpace(line), &rec); err != nil {
			return offset, prevSeq, count, fmt.Errorf("read journal %s: line %d: %w", path, lineNo, err)
		}
		if rec.Seq <= prevSeq {
			return offset, prevSeq, count, fmt.Errorf("read journal %s: line %d: seq %d is not greater than previous %d", path, lineNo, rec.Seq, prevSeq)
		}
		prevSeq = rec.Seq
		offset += int64(len(line))
		count++
		if rec.Seq > afterSeq && fn != nil {
			if err := fn(rec); err != nil {
				return offset, prevSeq, count, err
			}
		}
	}
}

// PruneJournal удаляет закрытые сегменты журнала, все записи которых имеют
// seq <= upToSeq. Активный (последний) сегмент никогда не удаляется.
// Returns: число удалённых файлов и первая ошибка удаления, если была.
func PruneJournal(path string, upToSeq int64) (int, error) {
	if upToSeq <= 0 {
		return 0, nil
	}
	segs, err := listJournalSegments(path)
	if err != nil {
		return 0, err
	}
	if len(segs) <= 1 {
		return 0, nil
	}
	var removed int
	var firstErr error
	for i := 0; i < len(segs)-1; i++ {
		if segs[i+1].startSeq-1 > upToSeq {
			continue
		}
		if err := os.Remove(segs[i].path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("prune journal %s: %w", segs[i].path, err)
			}
			continue
		}
		removed++
	}
	return removed, firstErr
}
