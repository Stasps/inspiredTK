package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"inspiredtk/server/internal/config"
	"inspiredtk/server/internal/persistence"
	"inspiredtk/server/internal/sim"
	"inspiredtk/server/internal/transport"
)

func dialTestWS(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func readTestMsg(t *testing.T, conn *websocket.Conn) transport.Message {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var msg transport.Message
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("read ws message: %v", err)
	}
	return msg
}

func sendTestCmd(t *testing.T, conn *websocket.Conn, cmdID, cmdName string) {
	t.Helper()
	err := conn.WriteJSON(transport.Message{
		Type:  transport.MessageTypeCommand,
		Cmd:   cmdName,
		CmdID: cmdID,
	})
	if err != nil {
		t.Fatalf("write cmd %s: %v", cmdID, err)
	}
}

func assertNoQueuedCommand(t *testing.T, srv *transport.Server) {
	t.Helper()
	deadline := time.After(80 * time.Millisecond)
	for {
		select {
		case ev := <-srv.Events():
			if ev.Kind == transport.EventCommand {
				t.Fatalf("repeat reached simulation queue: %+v", ev.Command)
			}
		case <-deadline:
			return
		}
	}
}

func waitQueuedCommand(t *testing.T, srv *transport.Server) transport.Event {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-srv.Events():
			if ev.Kind == transport.EventCommand {
				ev.Taken()
				return ev
			}
		case <-deadline:
			t.Fatal("timed out waiting for queued command")
		}
	}
}

func loadTestConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	cfg, err := config.Load("../../configs")
	if err != nil {
		t.Fatalf("load configs: %v", err)
	}
	dir := t.TempDir()
	cfg.World.DebugMode = true
	cfg.World.SnapshotPath = filepath.Join(dir, "snapshot.json")
	cfg.World.JournalPath = filepath.Join(dir, "journal.jsonl")
	cfg.World.EventLogPath = filepath.Join(dir, "events.jsonl")
	return cfg, dir
}

func saveSnapAndRotate(t *testing.T, cfg *config.Config, engine *sim.Engine, journal *persistence.Journal, at int64) {
	t.Helper()
	seq := journal.LastSeq()
	if err := persistence.SaveSnapshot(cfg.World.SnapshotPath, persistence.NewSnapshot(engine.World, at, seq, cfg.Hash)); err != nil {
		t.Fatalf("save snapshot at seq %d: %v", seq, err)
	}
	if err := journal.Rotate(); err != nil {
		t.Fatalf("rotate journal at seq %d: %v", seq, err)
	}
	if minSeq, ok := persistence.OldestSnapshotEventID(cfg.World.SnapshotPath); ok {
		if _, err := persistence.PruneJournal(cfg.World.JournalPath, minSeq); err != nil {
			t.Fatalf("prune journal up to %d: %v", minSeq, err)
		}
	}
}

// Проверяет восстановление памяти cmd_id после рестарта из обеих частей хвоста
// журнала: между самой старой копией снапшота (snapshot.3.json) и текущим
// snapshot.json (ack и ошибка command_failed), а также после snapshot.json.
func TestRestoreWorldRebuildsCmdIDMemoryAcrossBackupsAndTail(t *testing.T) {
	cfg, _ := loadTestConfig(t)
	logger := log.New(io.Discard, "", 0)

	battles, err := persistence.OpenEventLog(cfg.World.EventLogPath)
	if err != nil {
		t.Fatalf("open battles: %v", err)
	}
	defer battles.Close()

	journal, err := persistence.OpenJournal(cfg.World.JournalPath, time.Hour, nil)
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}

	t0 := time.Now().Unix() - 3600
	engine := sim.NewEngine(cfg, sim.NewWorld(cfg, t0), battles)
	saveSnapAndRotate(t, cfg, engine, journal, t0) // snap 0 (станет snapshot.3.json после 3 сохранений)

	// Команды перед snap 1 (попадут между snapshot.3.json и current).
	if _, err := journal.Append(t0+1, "alice", sim.CmdJoinPlayer, "", nil); err != nil {
		t.Fatalf("append join: %v", err)
	}
	info, err := engine.JoinPlayer("alice", t0+1)
	if err != nil {
		t.Fatalf("join alice: %v", err)
	}
	sid := info.Settlements[0].ID

	addOKData := map[string]any{"settlementId": sid, "concrete": float64(50)}
	if _, err := journal.Append(t0+2, "alice", "add_resources", "hist-ok", addOKData); err != nil {
		t.Fatalf("append hist-ok: %v", err)
	}
	if err := engine.ApplyCommand("alice", "add_resources", addOKData, t0+2); err != nil {
		t.Fatalf("apply hist-ok: %v", err)
	}

	badUpgradeData := map[string]any{"settlementId": sid, "building": "unknown_building"}
	if _, err := journal.Append(t0+3, "alice", "upgrade_building", "hist-err", badUpgradeData); err != nil {
		t.Fatalf("append hist-err: %v", err)
	}
	if err := engine.ApplyCommand("alice", "upgrade_building", badUpgradeData, t0+3); err == nil {
		t.Fatal("expected hist-err command to fail")
	}
	saveSnapAndRotate(t, cfg, engine, journal, t0+10) // snap 1 (станет snapshot.2.json)

	// Ещё два снапшота, чтобы snap 0 оказался в snapshot.3.json, а current был свежим.
	if _, err := journal.Append(t0+11, "alice", "add_resources", "mid-ok", addOKData); err != nil {
		t.Fatalf("append mid-ok: %v", err)
	}
	if err := engine.ApplyCommand("alice", "add_resources", addOKData, t0+11); err != nil {
		t.Fatalf("apply mid-ok: %v", err)
	}
	saveSnapAndRotate(t, cfg, engine, journal, t0+20) // snap 2 (станет snapshot.1.json)
	saveSnapAndRotate(t, cfg, engine, journal, t0+30) // snap 3 (current)

	// Команды в хвосте после current snapshot.json.
	if _, err := journal.Append(t0+31, "alice", "add_resources", "tail-ok", addOKData); err != nil {
		t.Fatalf("append tail-ok: %v", err)
	}
	if _, err := journal.Append(t0+32, "alice", "upgrade_building", "tail-err", badUpgradeData); err != nil {
		t.Fatalf("append tail-err: %v", err)
	}
	if err := journal.Close(); err != nil {
		t.Fatalf("close journal: %v", err)
	}

	// Имитация рестарта сервера.
	journal2, err := persistence.OpenJournal(cfg.World.JournalPath, time.Hour, nil)
	if err != nil {
		t.Fatalf("reopen journal: %v", err)
	}
	defer journal2.Close()

	wsServer := transport.NewServer()
	restored, _ := restoreWorld(logger, cfg, battles, journal2, wsServer, false)
	if restored == nil {
		t.Fatal("restored engine is nil")
	}

	httpSrv := httptest.NewServer(http.HandlerFunc(wsServer.HandleWebSocket))
	defer httpSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "?player=alice"
	conn := dialTestWS(t, wsURL)

	// Все 5 cmd_id должны вернуть прежние ответы без попадания в очередь симуляции.
	for _, id := range []string{"hist-ok", "mid-ok", "tail-ok"} {
		sendTestCmd(t, conn, id, "add_resources")
		msg := readTestMsg(t, conn)
		if msg.Type != transport.MessageTypeAck || msg.CmdID != id {
			t.Fatalf("repeat %q: got type=%s cmd_id=%q data=%s, want ack", id, msg.Type, msg.CmdID, msg.Data)
		}
	}
	for _, id := range []string{"hist-err", "tail-err"} {
		sendTestCmd(t, conn, id, "upgrade_building")
		msg := readTestMsg(t, conn)
		if msg.Type != transport.MessageTypeError || msg.CmdID != id || !strings.Contains(string(msg.Data), transport.CodeCommandFailed) {
			t.Fatalf("repeat %q: got type=%s cmd_id=%q data=%s, want command_failed", id, msg.Type, msg.CmdID, msg.Data)
		}
	}
	assertNoQueuedCommand(t, wsServer)
}

// Проверяет, что после рестарта помнятся ровно последние 64 cmd_id игрока,
// а более старые вытесняются и проходят как новые команды.
func TestRestoreWorldKeepsLast64CmdIDsPerPlayer(t *testing.T) {
	cfg, _ := loadTestConfig(t)
	logger := log.New(io.Discard, "", 0)

	battles, err := persistence.OpenEventLog(cfg.World.EventLogPath)
	if err != nil {
		t.Fatalf("open battles: %v", err)
	}
	defer battles.Close()

	journal, err := persistence.OpenJournal(cfg.World.JournalPath, time.Hour, nil)
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}

	t0 := time.Now().Unix() - 3600
	engine := sim.NewEngine(cfg, sim.NewWorld(cfg, t0), battles)
	saveSnapAndRotate(t, cfg, engine, journal, t0)

	if _, err := journal.Append(t0+1, "alice", sim.CmdJoinPlayer, "", nil); err != nil {
		t.Fatalf("append join: %v", err)
	}
	info, err := engine.JoinPlayer("alice", t0+1)
	if err != nil {
		t.Fatalf("join alice: %v", err)
	}
	sid := info.Settlements[0].ID

	// 70 команд (40 до снапшота, 30 после). Помниться должны c-07..c-70 (64 штуки).
	data := map[string]any{"settlementId": sid, "concrete": float64(1)}
	for i := 1; i <= 70; i++ {
		id := fmt.Sprintf("c-%02d", i)
		if _, err := journal.Append(t0+1+int64(i), "alice", "add_resources", id, data); err != nil {
			t.Fatalf("append %s: %v", id, err)
		}
		if err := engine.ApplyCommand("alice", "add_resources", data, t0+1+int64(i)); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		if i == 40 {
			saveSnapAndRotate(t, cfg, engine, journal, t0+50)
		}
	}
	if err := journal.Close(); err != nil {
		t.Fatalf("close journal: %v", err)
	}

	journal2, err := persistence.OpenJournal(cfg.World.JournalPath, time.Hour, nil)
	if err != nil {
		t.Fatalf("reopen journal: %v", err)
	}
	defer journal2.Close()

	wsServer := transport.NewServer()
	restoreWorld(logger, cfg, battles, journal2, wsServer, false)

	httpSrv := httptest.NewServer(http.HandlerFunc(wsServer.HandleWebSocket))
	defer httpSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "?player=alice"
	conn := dialTestWS(t, wsURL)

	// c-07 (самая старая из последних 64) и c-70 (последняя) возвращают ack без очереди.
	for _, id := range []string{"c-07", "c-70"} {
		sendTestCmd(t, conn, id, "add_resources")
		msg := readTestMsg(t, conn)
		if msg.Type != transport.MessageTypeAck || msg.CmdID != id {
			t.Fatalf("repeat %q: got type=%s cmd_id=%q data=%s, want ack", id, msg.Type, msg.CmdID, msg.Data)
		}
	}
	assertNoQueuedCommand(t, wsServer)

	// c-06 вытеснена и попадает в очередь симуляции как новая команда.
	sendTestCmd(t, conn, "c-06", "add_resources")
	ev := waitQueuedCommand(t, wsServer)
	if ev.Command.ID != "c-06" {
		t.Fatalf("evicted command id: got %q, want c-06", ev.Command.ID)
	}
}

// Проверяет, что один http.ServeMux обслуживает раздачу client/index.html по /
// и /?player=alice с Cache-Control: no-cache и WebSocket по /ws?player=alice.
func TestHTTPMuxServesClientAndWebSocket(t *testing.T) {
	clientDir, err := resolveClientDir(filepath.Join("..", "..", "..", "client"))
	if err != nil {
		t.Fatalf("resolveClientDir: %v", err)
	}
	wsServer := transport.NewServer()
	srv := httptest.NewServer(newHTTPMux(wsServer, clientDir))
	defer srv.Close()

	for _, path := range []string{"/", "/?player=alice"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status: got %d, want 200", path, resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("GET %s Cache-Control: got %q, want no-cache", path, got)
		}
		if !strings.Contains(string(body), "<title>Inspired Kingdoms</title>") {
			t.Fatalf("GET %s body does not look like client/index.html", path)
		}
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?player=alice"
	conn := dialTestWS(t, wsURL)
	sendTestCmd(t, conn, "ws-check-1", "add_resources")
	ev := waitQueuedCommand(t, wsServer)
	if ev.Command.ID != "ws-check-1" {
		t.Fatalf("expected command ws-check-1 over /ws, got %+v", ev.Command)
	}
}
