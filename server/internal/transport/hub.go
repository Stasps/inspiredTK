package transport

import "sort"

// Hub - реестр подключённых сессий. Не потокобезопасен: принадлежит
// горутине симуляции, которая добавляет и убирает сессии по событиям
// EventJoin и EventLeave. Отправка через Session.Send не блокирует.
type Hub struct {
	sessions map[*Session]struct{}
	players  map[string]map[*Session]struct{} // сессии (вкладки) игрока
}

// NewHub создаёт пустой реестр.
func NewHub() *Hub {
	return &Hub{
		sessions: make(map[*Session]struct{}),
		players:  make(map[string]map[*Session]struct{}),
	}
}

// Add регистрирует сессию.
func (h *Hub) Add(s *Session) {
	h.sessions[s] = struct{}{}
	if h.players[s.PlayerID] == nil {
		h.players[s.PlayerID] = make(map[*Session]struct{})
	}
	h.players[s.PlayerID][s] = struct{}{}
}

// Remove снимает сессию с учёта.
func (h *Hub) Remove(s *Session) {
	delete(h.sessions, s)
	delete(h.players[s.PlayerID], s)
	if len(h.players[s.PlayerID]) == 0 {
		delete(h.players, s.PlayerID)
	}
}

// Online сообщает, есть ли у игрока подключённая сессия.
func (h *Hub) Online(playerID string) bool {
	return len(h.players[playerID]) > 0
}

// Len возвращает число сессий.
func (h *Hub) Len() int {
	return len(h.sessions)
}

// Sessions возвращает сессии по возрастанию ID.
func (h *Hub) Sessions() []*Session {
	list := make([]*Session, 0, len(h.sessions))
	for s := range h.sessions {
		list = append(list, s)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	return list
}

// Send отправляет одной сессии уведомление. Состояние идёт не сюда, а в слот
// через Session.SendState.
func (h *Hub) Send(s *Session, msgType MessageType, payload interface{}) bool {
	return s.Send(Encode(msgType, payload))
}

// SendState кладёт снимок состояния игрока в слот каждой его сессии;
// сериализуют снимок сами сессии. Другим игрокам ничего не уходит.
func (h *Hub) SendState(playerID string, snapshot any) {
	for s := range h.players[playerID] {
		s.SendState(snapshot)
	}
}
