# Inspired Kingdoms

Браузерная многопользовательская стратегия в реальном времени (аналог Travian Kingdoms). Сервер авторитетен: вся экономика, бой и время считаются в Go-симуляции с ленивыми вычислениями ресурсов и планировщиком событий (тика как такового нет). Клиент — тонкий и получает только своё состояние (целиком, при каждом изменении); карту запрашивает областями.

## Основные возможности

- **Ленивые вычисления ресурсов** (Compute on Read): ресурсы вычисляются по формуле `rate * (now - last_update_at)` в момент чтения, а не тикают. «Жёсткие» события (стройка, марши, найм) обрабатываются планировщиком по серверному времени
- Генерация мира: квадратная карта с месторождениями ресурсов и лагерей мародёров (NPC-угроза, PvPvE)
- Экономика: производство ресурсов по прошедшему времени, строительство зданий с очередями, два вида складов (food / nonfood)
- Боевая система: марши армий, разрешение боёв, награды за лагеря
- Атаки мародёров по расписанию (интервал в часах, из конфига)
- Персистентность: снапшоты пишет отдельная горутина (fsync, rename, 3 прошлые копии); каждая команда, меняющая мир, до выполнения пишется в журнал команд (JSONL). Восстановление после падения = снапшот + повтор команд после его `lastEventId`; теряется не больше 1 с команд
- Весь контент (ресурсы, здания, юниты, бой, мир) - в валидируемых JSON-конфигах, без хардкода в коде
- Actor-модель состояния: одна горутина-владелец мира с очередью команд и планировщиком событий, без глобальных мьютексов

## Технологический стек

- **Go 1.26** - бэкенд и симуляция
- **Архитектура**: сервер-авторитетная, слоистая (Data / Game Logic / Transport / Storage), 
  событийно-ориентированная (без тика: планировщик событий min-heap по `fire_at` + 
  ленивые вычисления ресурсов Compute on Read), Actor-модель (один актор симуляции владеет состоянием), 
  без глобальных мьютексов
- **Конфиги**: JSON-файлы, версионируемые и валидируемые при старте
- **Хранение**: файловые снапшоты (JSON, с `version`, `serverTimeUnix`, `lastEventId`, `configHash`) + append-only журнал команд (JSONL, с `seq` и серверным временем) + журнал боёв для истории; всё за узкой границей пакета `persistence`, целевое решение - PostgreSQL (pgx/sqlc)
- **Транспорт**: WebSocket (`gorilla/websocket`) — реализован
- **Клиент**: debug HTML (`client/index.html`) — реализован, планируется полноценный 2D

## Установка и запуск

Требуется Go 1.26+.

```bash
# 1. Установить зависимости
cd server
go get github.com/gorilla/websocket

# 2. Собрать
go build ./cmd/server

# 3. Запустить (каталог configs - обязательный флаг)
./server -configs configs

# 4. Открыть клиент
# Открыть файл client/index.html в браузере (двойной клик или перетащить в окно браузера).
# Клиент сам подключается по WebSocket к ws://localhost:8080.
```

Как зайти в игру: запустить сервер (в окне терминала должна появиться строка `WebSocket server starting on :8080`), затем открыть `client/index.html`. Сервер пока локальный, без авторизации. Игрок задаётся в адресе страницы параметром `player`: `client/index.html?player=alice` и `client/index.html?player=bob` - две вкладки, у каждого своё поселение. Без параметра используется debug-игрок. Debug-панель видна всем игрокам, это временно (для тестов). Настоящая авторизация и проверка подключения не с localhost запланированы позже.

Если встроенный браузер не выполняет скрипты локального файла, раздайте папку `client` статическим сервером на порту 5500, например `cd client; python -m http.server 5500`, и откройте `http://127.0.0.1:5500/index.html?player=alice`. Порт 8080 занят игровым сервером, на нём статику не раздавать.

При первом старте генерируется новый мир и сразу записывается его снапшот. При последующих мир восстанавливается из снапшота (если он испорчен - из самой свежей прошлой копии `snapshot.1.json` ... `snapshot.3.json`) и повтора журнала команд с номером больше `lastEventId` снапшота. Планировщик восстанавливает min-heap из событий в снапшоте и пакетно обрабатывает события, чьё `fire_at` прошло во время простоя. Остановка по Ctrl+C / SIGTERM дожидается записи финального снапшота.

Если после падения изменились конфиги, а в журнале есть команды после снапшота, сервер не стартует: повтор по другим конфигам дал бы другой мир. Верните старые конфиги, запустите и остановите сервер по Ctrl+C, затем меняйте конфиги; или запустите с флагом `-replay-new-config`, чтобы повторить по новым.

Игра в тестовом режиме: чтобы начать новый мир (или если сервер пишет, что версия снапшота не поддерживается), остановите сервер и удалите файлы мира в `server/data/`: `snapshot*.json`, `journal.jsonl`, `events.jsonl`. Удалить только снапшот нельзя: журналы от прошлого мира сервер не примет.

Пути задаются в `server/configs/world.json`: снапшот `snapshotPath`, журнал команд `journalPath`, журнал боёв `eventLogPath`; по умолчанию - `server/data/`.

Тесты:

```bash
cd server
go test ./...
```

Проверка гонок (`go test -race`) требует C-компилятора (cgo). На Windows установить один раз: `winget install -e --id BrechtSanders.WinLibs.POSIX.UCRT`, затем открыть новое окно терминала. Запуск: `$env:CGO_ENABLED=1; go test -race ./...` (PowerShell).

## Примеры использования

Сборка движка вручную (как делает `cmd/server`):

```go
cfg, err := config.Load("configs")
if err != nil {
    log.Fatal(err)
}

events, _ := persistence.OpenEventLog(cfg.World.EventLogPath)
world := sim.NewWorld(cfg, time.Now().Unix()) // или persistence.LoadSnapshot(...)
engine := sim.NewEngine(cfg, world, events)

// Ленивый пересчёт ресурсов - при чтении состояния поселения:
state, err := engine.GetSettlementState(settlementID, time.Now().Unix())

// «Жёсткие» события (стройка, прибытие марша, действия лагеря) - через планировщик:
engine.Advance(time.Now().Unix()) // применить все события с fire_at <= now по порядку (fire_at, seq)
```

Цикл актора симуляции в `server/cmd/server/main.go` (сокращённо: без обработки ошибок и остановки):

```go
// Таймер взводится на ближайшее событие кучи; тикера симуляции нет.
wake := time.NewTimer(time.Hour)
var wakeC <-chan time.Time
rearm := func() {
    wake.Stop()
    wakeC = nil
    if next, ok := engine.NextEventUnix(); ok {
        wake.Reset(max(time.Until(time.Unix(next, 0)), 0))
        wakeC = wake.C
    }
}
rearm()

// Состояние уходит только помеченным игрокам и только своё; JSON из снимка
// собирает горутина записи сессии.
flush := func() {
    now := time.Now().Unix()
    for _, playerID := range engine.ChangedPlayers(now) {
        if hub.Online(playerID) {
            hub.SendState(playerID, engine.PlayerState(playerID, now))
        }
    }
}

snapTick := time.NewTicker(time.Duration(cfg.World.SnapshotIntervalSeconds) * time.Second)
for {
    select {
    case <-wakeC:
        engine.Advance(time.Now().Unix())
        flush()
        rearm()
    case ev := <-wsServer.Events(): // вход, выход, команда игрока
        switch ev.Kind {
        case transport.EventJoin:
            now := time.Now().Unix()
            engine.Advance(now)
            info, _ := engine.JoinPlayer(ev.Session.PlayerID, now)
            flush()
            hub.Add(ev.Session)
            hub.Send(ev.Session, transport.MessageTypeHello, info)
            ev.Session.SendState(engine.PlayerState(info.PlayerID, now))
        case transport.EventLeave:
            hub.Remove(ev.Session)
        case transport.EventCommand:
            ev.Taken()
            now := nowUnix()  // часы сервера не идут назад
            engine.Advance(now) // перед командой применены все события с fire_at <= now
            // меняющая мир команда пишется в журнал с тем же now, затем выполняется
            replyType, reply, _ := executeCommand(engine, journal, ev.Session.PlayerID, ev.Command, now)
            if readOnlyCommands[ev.Command.Name] {
                ev.ReplyLater(replyType, reply) // ответ только отправителю
            } else {
                ev.Reply(transport.EncodeReply(replyType, ev.Command.ID, reply), true)
            }
            flush()
        }
        rearm()
    case <-snapTick.C:
        // Симуляция только сериализует мир (куча событий внутри World), на
        // диск пишет отдельная горутина.
        data, _ := persistence.EncodeSnapshot(persistence.NewSnapshot(engine.World, nowUnix(), journal.LastSeq(), cfg.Hash))
        snapshots.Save(data)
    }
}
```

Добавление здания - через конфиг, не код (`server/configs/buildings.json`):

```json
{
  "id": "woodcutter",
  "levels": [
    { "level": 1, "cost": { "wood": 40, "stone": 10 }, "buildSeconds": 30, "productionPerHour": 12 }
  ]
}
```

## Структура проекта

```
inspiredTK/
├── AGENTS.md              # Правила работы агентов над проектом
├── client/                # Debug HTML-клиент (WebSocket)
├── documentation/         # Общая документация и планы
│   ├── concept-doc.md     # Видение игры, философия, референсы
│   ├── game-design.md     # Детальное ТЗ: механики, сезоны, эндгейм
│   ├── architecture.md    # Техническая архитектура, запреты, сетевые правила
│   ├── save-structure.md  # Формат снапшота, моменты пересчёта
│   ├── art-direction.md   # Арт-направление
│   ├── roadmap.md         # План разработки
│   └── ...                # quality-attributes, polishing, ideas
├── modules/               # Методические модули (Go, сеть, генерация изображений)
├── ref-balance/           # Эталонные данные баланса из Travian (CSV)
└── server/                # Бэкенд-симуляция (Go)
    ├── cmd/server/        # Точка входа: HTTP/WebSocket + планировщик + снапшоты
    ├── configs/           # Весь игровой контент: world, resources, buildings, units, combat
    ├── data/              # Снапшоты и журнал событий (runtime)
    └── internal/
        ├── config/        # Слой Data: загрузка и валидация конфигов
        ├── domain/        # Типы состояния мира
        ├── sim/           # Слой Game Logic: Engine, планировщик, бой, марши
        ├── persistence/   # Слой Storage: снапшоты + журнал событий
        ├── transport/     # Слой Transport: WebSocket
        └── util/          # Фиксированная точность (милли-единицы)
```

Слои зависят только внутрь: `cmd -> sim -> domain/config/persistence`. Домен не зависит от транспорта и хранения - это позволяет менять клиент и БД без переписывания логики (см. `documentation/architecture.md`).

## Источник баланса

Числовые значения (стоимость зданий, характеристики юнитов, скорость производства, время найма) берутся из **TravianZ (T3.6)** как справочный материал. Код PHP не копируется: все структуры данных и логика на Go — авторские. Справочные материалы лежат в `ref-balance/` и не являются частью проекта. Фракции и визуал — собственные.
