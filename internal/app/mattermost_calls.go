package app

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"
	"github.com/vmihailenco/msgpack/v5"
)

type mmSocket struct {
	ms      *mmSession
	conn    *websocket.Conn
	id      string
	out     chan []byte
	done    chan struct{}
	once    sync.Once
	eventMu sync.Mutex
	seq     int64
	voiceID string // original connection ID survives WebSocket reconnects
}

type mmAction struct {
	Action string                     `json:"action" msgpack:"action"`
	Seq    int64                      `json:"seq" msgpack:"seq"`
	Data   map[string]json.RawMessage `json:"data" msgpack:"-"`
}

func (ws *mmSocket) close() { ws.once.Do(func() { close(ws.done); _ = ws.conn.Close() }) }
func (ws *mmSocket) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case <-ws.done:
	case ws.out <- b:
	default:
		ws.close()
	}
}
func (ws *mmSocket) event(event string, data mmObject, channel string) {
	ws.eventMu.Lock()
	defer ws.eventMu.Unlock()
	ws.send(mmObject{"event": event, "data": data, "seq": ws.seq, "broadcast": mmObject{"channel_id": channel, "team_id": mmTeam, "user_id": "", "omit_users": mmObject{}}})
	ws.seq++
}
func (ws *mmSocket) reply(seq int64, err error) {
	status := "OK"
	m := mmObject{"status": status, "seq_reply": seq, "data": mmObject{}}
	if err != nil {
		m["status"] = "FAIL"
		m["error"] = mmObject{"id": "z228.mattermost.websocket", "message": err.Error(), "status_code": 400}
	}
	ws.send(m)
}

func (g *mattermost) websocket(w http.ResponseWriter, r *http.Request) {
	ms := g.authenticate(r)
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20)
	if ms == nil {
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		var auth struct {
			Action string `json:"action"`
			Seq    int64  `json:"seq"`
			Data   struct {
				Token string `json:"token"`
			} `json:"data"`
		}
		if conn.ReadJSON(&auth) != nil || auth.Action != "authentication_challenge" {
			_ = conn.Close()
			return
		}
		r = r.Clone(r.Context())
		r.Header = r.Header.Clone()
		r.Header.Set("Authorization", "Bearer "+auth.Data.Token)
		ms = g.authenticate(r)
		if ms == nil {
			_ = conn.WriteJSON(mmObject{"status": "FAIL", "seq_reply": auth.Seq, "error": mmObject{"status_code": 401, "message": "Неверная сессия."}})
			_ = conn.Close()
			return
		}
		_ = conn.WriteJSON(mmObject{"status": "OK", "seq_reply": auth.Seq})
	}
	ws := &mmSocket{ms: ms, conn: conn, id: randomHex(13), out: make(chan []byte, 512), done: make(chan struct{})}
	ms.mu.Lock()
	ms.sockets[ws] = true
	ms.mu.Unlock()
	defer func() {
		ws.close()
		ms.commandMu.Lock()
		ms.mu.Lock()
		delete(ms.sockets, ws)
		isCall := ms.call == ws
		ms.mu.Unlock()
		if isCall {
			// Мобильный Calls переподключает WebSocket до 30 секунд, сохраняя pc.
			// За это время не уничтожаем голос, а новый сокет заберёт ту же сессию.
			time.AfterFunc(30*time.Second, func() {
				ms.commandMu.Lock()
				defer ms.commandMu.Unlock()
				ms.mu.Lock()
				current := ms.call == ws
				if current {
					ms.call = nil
				}
				ms.mu.Unlock()
				if current {
					g.h.handle(ms.s, &inMsg{Type: "voice-leave"})
				}
			})
		}
		ms.commandMu.Unlock()
	}()
	go ws.writeLoop()
	ws.event("hello", mmObject{"server_version": mmVersion, "connection_id": ws.id}, "")
	_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(readTimeout)) })
	for {
		kind, b, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		a, err := mmReadAction(kind, b)
		if err != nil {
			ws.reply(0, err)
			continue
		}
		if err = ws.action(a); err != nil {
			ws.reply(a.Seq, err)
			if strings.HasPrefix(a.Action, mmCalls) {
				ws.event(mmCalls+"error", mmObject{"connID": ws.id, "message": err.Error()}, "")
			}
		} else {
			ws.reply(a.Seq, nil)
		}
	}
}
func (ws *mmSocket) writeLoop() {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	defer ws.close()
	for {
		select {
		case <-ws.done:
			return
		case <-ws.ms.s.done:
			return
		case b := <-ws.out:
			_ = ws.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if ws.conn.WriteMessage(websocket.TextMessage, b) != nil {
				return
			}
		case <-t.C:
			if ws.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)) != nil {
				return
			}
		}
	}
}

// SDP мобильного клиента приходит в бинарном MessagePack-кадре, сжатым zlib.
// Ограничиваем и кадр (SetReadLimit), и распакованные данные.
func mmReadAction(kind int, b []byte) (mmAction, error) {
	var a mmAction
	if kind == websocket.TextMessage {
		err := json.Unmarshal(b, &a)
		return a, err
	}
	if kind != websocket.BinaryMessage {
		return a, errors.New("Неподдерживаемый кадр.")
	}
	var wire struct {
		Action string `msgpack:"action"`
		Seq    int64  `msgpack:"seq"`
		Data   struct {
			Data []byte `msgpack:"data"`
		} `msgpack:"data"`
	}
	if err := msgpack.Unmarshal(b, &wire); err != nil {
		return a, err
	}
	if wire.Action != mmCalls+"sdp" {
		return a, errors.New("Неподдерживаемая бинарная команда.")
	}
	z, err := zlib.NewReader(bytes.NewReader(wire.Data.Data))
	if err != nil {
		return a, err
	}
	defer z.Close()
	raw, err := io.ReadAll(io.LimitReader(z, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return a, errors.New("Слишком большой SDP.")
	}
	data, _ := json.Marshal(string(raw))
	return mmAction{Action: wire.Action, Seq: wire.Seq, Data: map[string]json.RawMessage{"data": data}}, nil
}
func mmActionString(a mmAction, key string) string {
	var s string
	_ = json.Unmarshal(a.Data[key], &s)
	return s
}

func (ws *mmSocket) action(a mmAction) error {
	ms := ws.ms
	g := ms.g
	select {
	case <-ms.s.done:
		return errors.New("Сессия завершена.")
	default:
	}
	ms.commandMu.Lock()
	defer ms.commandMu.Unlock()
	switch a.Action {
	case "authentication_challenge":
		return nil
	case "ping":
		return nil
	case "user_typing":
		g.h.handle(ms.s, &inMsg{Type: "typing", ChannelID: mmNumber(mmActionString(a, "channel_id"), 'c')})
		return nil
	case mmCalls + "join":
		id := mmNumber(mmActionString(a, "channelID"), 'c')
		ch, err := g.h.opts.Store.Channel(context.Background(), id)
		if err != nil || ch.Kind != "voice" {
			return errors.New("Выберите голосовой канал z228.")
		}
		ms.mu.Lock()
		old := ms.call
		ms.call = ws
		ws.voiceID = ws.id
		ms.mu.Unlock()
		if old != nil && old != ws {
			old.close()
		}
		g.h.voiceJoinMode(ms.s, id, ws.id, true)
		g.h.mu.Lock()
		peer := ms.s.peer
		g.h.mu.Unlock()
		if peer == nil {
			return errors.New("Не удалось подключиться к голосу.")
		}
		ws.event(mmCalls+"join", mmObject{"connID": ws.id}, "")
		return nil
	case mmCalls + "leave":
		ms.mu.Lock()
		current := ms.call == ws
		if current {
			ms.call = nil
		}
		ms.mu.Unlock()
		if current {
			g.h.handle(ms.s, &inMsg{Type: "voice-leave"})
		}
		return nil
	case mmCalls + "reconnect":
		ms.mu.Lock()
		old := ms.call
		if old == nil || old.voiceID != mmActionString(a, "originalConnID") || old.id != mmActionString(a, "prevConnID") {
			ms.mu.Unlock()
			return errors.New("Голосовая сессия завершена. Подключитесь к каналу снова.")
		}
		ws.voiceID = old.voiceID
		ms.call = ws
		ms.mu.Unlock()
		old.close()
		g.h.mu.Lock()
		peer := ms.s.peer
		g.h.mu.Unlock()
		if peer == nil {
			return errors.New("Голосовая сессия завершена.")
		}
		peer.RestartICE()
		return nil
	case mmCalls + "sdp", mmCalls + "ice":
		ms.mu.Lock()
		current := ms.call == ws
		ms.mu.Unlock()
		if !current {
			return errors.New("Сначала войдите в голосовой канал.")
		}
		g.h.mu.Lock()
		peer := ms.s.peer
		g.h.mu.Unlock()
		if peer == nil {
			return errors.New("Голосовое соединение закрыто.")
		}
		if a.Action == mmCalls+"ice" {
			var c webrtc.ICECandidateInit
			if err := json.Unmarshal([]byte(mmActionString(a, "data")), &c); err != nil {
				return err
			}
			return peer.HandleCandidate(c)
		}
		var desc webrtc.SessionDescription
		if err := json.Unmarshal([]byte(mmActionString(a, "data")), &desc); err != nil {
			return err
		}
		if desc.Type == webrtc.SDPTypeOffer {
			return peer.HandleOffer(desc.SDP)
		}
		if desc.Type == webrtc.SDPTypeAnswer {
			return peer.HandleAnswer(desc.SDP)
		}
		return errors.New("Неподдерживаемый тип SDP.")
	case mmCalls + "mute", mmCalls + "unmute":
		ms.mu.Lock()
		current := ms.call == ws
		ms.mu.Unlock()
		if !current {
			return errors.New("Сначала войдите в голосовой канал.")
		}
		muted := a.Action == mmCalls+"mute"
		g.h.handle(ms.s, &inMsg{Type: "voice-state", Muted: &muted})
		return nil
	case mmCalls + "metric", mmCalls + "react", mmCalls + "raise_hand", mmCalls + "unraise_hand":
		return nil
	}
	return errors.New("Неизвестная команда Mattermost.")
}

func (ms *mmSession) signal(m mmObject) {
	ms.mu.Lock()
	ws := ms.call
	ms.mu.Unlock()
	if ws == nil || mmString(m, "joinId") != ws.voiceID {
		return
	}
	var data mmObject
	switch mmString(m, "type") {
	case "rtc-offer":
		data = mmObject{"type": "offer", "sdp": m["sdp"]}
	case "rtc-answer":
		data = mmObject{"type": "answer", "sdp": m["sdp"]}
	case "rtc-candidate":
		data = mmObject{"type": "candidate", "candidate": m["candidate"]}
	}
	ws.event(mmCalls+"signal", mmObject{"connID": ws.id, "data": mmMarshal(data)}, "")
}

func (g *mattermost) callStates(users []userView) []mmObject {
	rooms := map[int64][]mmObject{}
	owners := map[int64]string{}
	// Caller holds no Hub lock. Copy gateway transport IDs separately.
	g.mu.Lock()
	ids := map[string]string{}
	for _, ms := range g.sessions {
		ms.mu.Lock()
		if ms.call != nil {
			ids[ms.s.id] = ms.call.voiceID
		}
		ms.mu.Unlock()
	}
	g.mu.Unlock()
	for _, u := range users {
		if u.VoiceChannel == 0 {
			continue
		}
		sid := ids[u.ID]
		if sid == "" {
			sid = "w" + u.ID + "0"
		}
		uid := mmUserID(u.Nickname)
		rooms[u.VoiceChannel] = append(rooms[u.VoiceChannel], mmObject{"session_id": sid, "user_id": uid, "unmuted": !u.Muted && !u.ServerMuted && !u.Deafened, "raised_hand": 0})
		owners[u.VoiceChannel] = uid
	}
	chs, _ := g.h.opts.Store.Channels(context.Background())
	out := []mmObject{}
	g.mu.Lock()
	defer g.mu.Unlock()
	for id := range g.calls {
		if len(rooms[id]) == 0 {
			delete(g.calls, id)
		}
	}
	for _, ch := range chs {
		if ch.Kind != "voice" {
			continue
		}
		cid := mmID('c', ch.ID)
		item := mmObject{"channel_id": cid, "enabled": true}
		if sessions := rooms[ch.ID]; len(sessions) > 0 {
			sort.Slice(sessions, func(i, j int) bool { return mmString(sessions[i], "session_id") < mmString(sessions[j], "session_id") })
			meta := g.calls[ch.ID]
			if meta == nil {
				meta = mmObject{"id": randomHex(13), "start_at": time.Now().UnixMilli(), "owner_id": owners[ch.ID]}
				g.calls[ch.ID] = meta
			}
			item["call"] = mmObject{"id": meta["id"], "start_at": meta["start_at"], "sessions": sessions, "thread_id": "", "post_id": "", "screen_sharing_session_id": "", "owner_id": meta["owner_id"], "host_id": meta["owner_id"], "dismissed_notification": mmObject{}}
		}
		out = append(out, item)
	}
	return out
}

func (ms *mmSession) presence(m mmObject) {
	var users []userView
	_ = json.Unmarshal([]byte(mmMarshal(m["users"])), &users)
	for _, u := range users {
		ms.g.user(u.Nickname)
	}
	states := ms.g.callStates(users)
	active := map[string]string{}
	for _, state := range states {
		cid := mmString(state, "channel_id")
		call, ok := state["call"].(mmObject)
		if !ok {
			continue
		}
		encoded := mmMarshal(call)
		active[cid] = encoded
		if ms.previousCalls[cid] != encoded {
			ms.emit(mmCalls+"call_state", mmObject{"channel_id": cid, "call": encoded}, cid)
		}
	}
	for cid := range ms.previousCalls {
		if active[cid] == "" {
			ms.emit(mmCalls+"call_end", mmObject{}, cid)
		}
	}
	ms.previousCalls = active
}

func (g *mattermost) callsREST(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	switch r.PathValue("path") {
	case "version":
		mmJSON(w, 200, mmObject{"version": "0.26.0", "build": "z228", "rtc_server": "embedded"})
		return
	case "config":
		mmJSON(w, 200, mmObject{
			"ICEServers": []string{}, "ICEServersConfigs": []any{}, "DefaultEnabled": false, "MaxCallParticipants": 0,
			"NeedsTURNCredentials": false, "AllowScreenSharing": false, "EnableRecordings": false, "EnableSimulcast": false,
			"EnableRinging": false, "EnableTranscriptions": false, "EnableLiveCaptions": false, "HostControlsAllowed": false,
			"EnableAV1": false, "GroupCallsAllowed": true, "EnableDCSignaling": false, "EnableVideo": false, "EnableSIPOutbound": false,
		})
		return
	}
	g.h.mu.Lock()
	users := g.h.usersLocked()
	g.h.mu.Unlock()
	states := g.callStates(users)
	if r.PathValue("path") == "channels" {
		mmJSON(w, 200, states)
		return
	}
	for _, s := range states {
		if s["channel_id"] == r.PathValue("path") {
			mmJSON(w, 200, s)
			return
		}
	}
	mmError(w, 404, "Метод Calls или голосовой канал не найден.")
}
