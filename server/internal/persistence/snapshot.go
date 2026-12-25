// Package persistence - слой Persistence: JSON-снапшоты состояния, журнал
// команд и журнал боёв (documentation/save-structure.md, documentation/architecture.md,
// «Персистентность»). Это узкая граница хранилища: при переходе на
// PostgreSQL меняется только реализация этого пакета.
package persistence

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"inspiredtk/server/internal/domain"
)

// SnapshotBackups - сколько прошлых снапшотов хранится рядом с текущим
// (snapshot.1.json - предыдущий, snapshot.2.json - перед ним и так далее).
const SnapshotBackups = 3

// Snapshot - снимок состояния сервера. Поле version обязательно с первой
// версии; все количественные значения - целые числа. Номера тика нет:
// симуляция событийная, планировщик лежит внутри World.
// LastEventID - номер последней записи журнала команд, уже применённой к
// World: восстановление = снапшот + записи с номером больше LastEventID.
// ConfigHash - отпечаток конфигов, с которыми записан снапшот: повтор
// журнала по другим конфигам дал бы другой мир.
type Snapshot struct {
	Version        int           `json:"version"`
	ServerTimeUnix int64         `json:"serverTimeUnix"`
	LastEventID    int64         `json:"lastEventId"`
	ConfigHash     string        `json:"configHash"`
	World          *domain.World `json:"world"`
}

// NewSnapshot собирает снапшот из состояния мира.
// Parameters:
//   - w: состояние мира
//   - serverTimeUnix: серверный таймстамп снятия
//   - lastEventID: номер последней применённой записи журнала команд
//   - configHash: отпечаток конфигов (config.Config.Hash)
//
// Returns: готовый снапшот с текущей версией формата.
func NewSnapshot(w *domain.World, serverTimeUnix, lastEventID int64, configHash string) *Snapshot {
	return &Snapshot{
		Version:        domain.SnapshotVersion,
		ServerTimeUnix: serverTimeUnix,
		LastEventID:    lastEventID,
		ConfigHash:     configHash,
		World:          w,
	}
}

// EncodeSnapshot сериализует снапшот в компактный JSON. Вызывается в
// горутине симуляции: результат - независимая копия мира, которую дальше
// пишет SnapshotWriter, не трогая живое состояние.
func EncodeSnapshot(s *Snapshot) ([]byte, error) {
	if s == nil || s.World == nil {
		return nil, errors.New("encode snapshot: nil snapshot")
	}
	data, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("encode snapshot: %w", err)
	}
	return data, nil
}

// SaveSnapshot синхронно сериализует и пишет снапшот (старт сервера, тесты).
func SaveSnapshot(path string, s *Snapshot) error {
	data, err := EncodeSnapshot(s)
	if err != nil {
		return fmt.Errorf("save snapshot %s: %w", path, err)
	}
	return WriteSnapshotFile(path, data)
}

// backupPath - путь n-й прошлой копии: data/snapshot.json -> data/snapshot.2.json.
func backupPath(path string, n int) string {
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + "." + strconv.Itoa(n) + ext
}

// WriteSnapshotFile пишет сериализованный снапшот на диск: временный файл,
// fsync, сдвиг прошлых копий, rename на место текущего. Крах во время
// записи не портит текущий снапшот; если крах пришёлся между сдвигом копий
// и rename, текущего файла нет, и загрузка берёт snapshot.1.json.
// Parameters:
//   - path: путь текущего снапшота
//   - data: результат EncodeSnapshot (компактный JSON)
func WriteSnapshotFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("save snapshot %s: %w", path, err)
	}
	// Отступы - для чтения снапшота человеком при отладке; делаются здесь,
	// в горутине писателя, а не в горутине симуляции.
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, data, "", "  "); err != nil {
		return fmt.Errorf("save snapshot %s: %w", path, err)
	}
	tmp := path + ".tmp"
	if err := writeFileSync(tmp, pretty.Bytes()); err != nil {
		return fmt.Errorf("save snapshot %s: %w", path, err)
	}
	for n := SnapshotBackups; n >= 1; n-- {
		from := path
		if n > 1 {
			from = backupPath(path, n-1)
		}
		if err := os.Rename(from, backupPath(path, n)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("save snapshot %s: rotate backup: %w", path, err)
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("save snapshot %s: %w", path, err)
	}
	syncDir(filepath.Dir(path))
	return nil
}

// writeFileSync пишет файл и дожидается его записи на диск (fsync).
func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// syncDir сбрасывает на диск запись каталога после rename. На Windows
// каталог так не синхронизируется; там rename надёжен и без этого.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// ErrSnapshotVersion - снапшот записан другой версией формата. Миграций
// нет (игра в тестовом режиме): такой мир удаляют и генерируют заново.
var ErrSnapshotVersion = errors.New("unsupported snapshot version")

// LoadSnapshot читает текущий снапшот, а если его нет или он не читается -
// самую свежую прошлую копию.
// Returns: снапшот, путь файла, из которого он прочитан, и ошибки
// пропущенных битых файлов (их стоит показать в логе); (nil, "", nil, nil),
// если снапшотов нет совсем - мир нужно генерировать заново. Ошибка версии
// формата не обходится копиями: они той же версии.
func LoadSnapshot(path string) (*Snapshot, string, []error, error) {
	var skipped []error
	candidates := []string{path}
	for n := 1; n <= SnapshotBackups; n++ {
		candidates = append(candidates, backupPath(path, n))
	}
	for _, p := range candidates {
		s, err := loadSnapshotFile(p)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case errors.Is(err, ErrSnapshotVersion):
			return nil, "", skipped, err
		case err != nil:
			skipped = append(skipped, err)
			continue
		}
		return s, p, skipped, nil
	}
	if len(skipped) > 0 {
		return nil, "", skipped, fmt.Errorf("load snapshot %s: no readable snapshot or backup", path)
	}
	return nil, "", nil, nil
}

func loadSnapshotFile(path string) (*Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("load snapshot %s: %w", path, err)
	}
	var s Snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("load snapshot %s: %w", path, err)
	}
	if s.Version != domain.SnapshotVersion {
		return nil, fmt.Errorf("load snapshot %s: %w %d (current %d)", path, ErrSnapshotVersion, s.Version, domain.SnapshotVersion)
	}
	if s.World == nil {
		return nil, fmt.Errorf("load snapshot %s: missing world", path)
	}
	return &s, nil
}

// OldestSnapshotEventID возвращает минимальный lastEventId среди всех
// читаемых сохранённых снапшотов (текущий и SnapshotBackups прошлых копий).
// Используется при обрезке журнала команд: хвост после самой старой копии
// сохраняется на диске.
// Returns: (minLastEventID, true), если найден хотя бы один валидный снапшот,
// иначе (0, false).
func OldestSnapshotEventID(path string) (int64, bool) {
	candidates := []string{path}
	for n := 1; n <= SnapshotBackups; n++ {
		candidates = append(candidates, backupPath(path, n))
	}
	var (
		minSeq int64
		found  bool
	)
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var meta struct {
			Version     int   `json:"version"`
			LastEventID int64 `json:"lastEventId"`
		}
		if err := json.Unmarshal(data, &meta); err != nil {
			continue
		}
		if meta.Version != domain.SnapshotVersion {
			continue
		}
		if !found || meta.LastEventID < minSeq {
			minSeq = meta.LastEventID
			found = true
		}
	}
	return minSeq, found
}

// LoadOldestSnapshot читает самую старую валидную прошлую копию снапшота с
// LastEventID меньше beforeEventID. Если configHash не пуст, копии с другим
// отпечатком конфигов пропускаются. Используется при старте сервера для
// восстановления памяти ответов по cmd_id из хвоста журнала без изменения
// формата снапшота.
// Parameters:
//   - path: базовый путь текущего снапшота
//   - beforeEventID: верхняя граница lastEventId (обычно из текущего снапшота)
//   - configHash: требуемый отпечаток конфигов или пустая строка без фильтра
//
// Returns: снапшот и путь файла, из которого он прочитан, либо (nil, "").
func LoadOldestSnapshot(path string, beforeEventID int64, configHash string) (*Snapshot, string) {
	for n := SnapshotBackups; n >= 1; n-- {
		p := backupPath(path, n)
		s, err := loadSnapshotFile(p)
		if err != nil {
			continue
		}
		if s.LastEventID >= beforeEventID {
			continue
		}
		if configHash != "" && s.ConfigHash != configHash {
			continue
		}
		return s, p
	}
	return nil, ""
}

// SnapshotWriter - отдельный писатель снапшотов: горутина симуляции отдаёт
// ему готовые байты и сразу продолжает работу. Если писатель ещё занят,
// ожидающий снапшот заменяется свежим (старый уже не нужен).
type SnapshotWriter struct {
	path       string
	pending    chan []byte
	done       chan struct{}
	onError    func(error)
	afterWrite func() error
	mu         sync.Mutex
	closed     bool
}

// NewSnapshotWriter запускает горутину писателя.
// Parameters:
//   - path: путь текущего снапшота
//   - onError: куда сообщать об ошибке записи (лог); запись следующего
//     снапшота после ошибки продолжается
func NewSnapshotWriter(path string, onError func(error)) *SnapshotWriter {
	w := &SnapshotWriter{
		path:    path,
		pending: make(chan []byte, 1),
		done:    make(chan struct{}),
		onError: onError,
	}
	go w.loop()
	return w
}

// SetAfterWrite задаёт хук, который вызывается в горутине писателя после
// каждой успешной записи снапшота (например, обрезка старых сегментов
// журнала команд). Ошибки и паники хука передаются в onError.
func (w *SnapshotWriter) SetAfterWrite(fn func() error) {
	w.mu.Lock()
	w.afterWrite = fn
	w.mu.Unlock()
}

func (w *SnapshotWriter) loop() {
	defer close(w.done)
	for data := range w.pending {
		if err := w.write(data); err != nil {
			if w.onError != nil {
				w.onError(err)
			}
			continue
		}
		w.mu.Lock()
		fn := w.afterWrite
		w.mu.Unlock()
		if fn != nil {
			if err := w.runAfterWrite(fn); err != nil && w.onError != nil {
				w.onError(err)
			}
		}
	}
}

func (w *SnapshotWriter) runAfterWrite(fn func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("snapshot after-write %s: panic: %v", w.path, r)
		}
	}()
	return fn()
}

// write пишет один снапшот; паника записи превращается в ошибку, чтобы
// писатель не уронил сервер и продолжил со следующим снапшотом.
func (w *SnapshotWriter) write(data []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("save snapshot %s: panic: %v", w.path, r)
		}
	}()
	return WriteSnapshotFile(w.path, data)
}

// Save ставит снапшот на запись и не ждёт диска. Вызывать из одной
// горутины (симуляции).
func (w *SnapshotWriter) Save(data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	// Отправитель один, поэтому после выброса устаревшего место есть.
	select {
	case <-w.pending:
	default:
	}
	w.pending <- data
}

// Close дожидается записи последнего поставленного снапшота и останавливает
// писателя. Финальный снапшот при остановке сервера: Save, затем Close.
func (w *SnapshotWriter) Close() {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.pending)
	}
	w.mu.Unlock()
	<-w.done
}
