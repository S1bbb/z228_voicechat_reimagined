package app

// Необязательный адаптер мобильного Mattermost. Вход и команды проходят через
// обычные сессии Hub; отдельной базы пользователей, каналов или сообщений нет.
import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"zalupa228local/internal/store"
)

const mmVersion = "11.7.0" // версия совместимого API, не версия сервера z228
const mmTeam = "t0000000000000000000000000"
const mmCalls = "custom_com.mattermost.calls_"

type mmObject = map[string]any

type mattermost struct {
	h            *Hub
	mu           sync.Mutex
	loginMu      sync.Mutex
	sessions     map[string]*mmSession
	names        map[string]string
	router       *http.ServeMux
	calls        map[int64]mmObject
	clientSecret string
}

type mmSession struct {
	g             *mattermost
	s             *session
	token         string
	expires       time.Time
	commandMu     sync.Mutex
	mu            sync.Mutex
	sockets       map[*mmSocket]bool
	wait          chan mmObject
	match         func(mmObject) bool
	call          *mmSocket
	preferences   []mmObject
	lastViewed    map[int64]int64
	previousCalls map[string]string
	finished      chan struct{}
}

// MattermostHandler создаётся один раз и монтируется только при -mattermost.
// Close вызывается при остановке HTTP-сервера, завершая мобильные сессии.
func (h *Hub) MattermostHandler() (http.Handler, func()) {
	g := &mattermost{h: h, sessions: map[string]*mmSession{}, names: map[string]string{}, calls: map[int64]mmObject{}}
	g.clientSecret = h.opts.AdminPassword
	if g.clientSecret == "" {
		g.clientSecret = randomHex(32)
	}
	g.routes()
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				g.mu.Lock()
				var expired []*mmSession
				for _, s := range g.sessions {
					if time.Now().After(s.expires) {
						expired = append(expired, s)
					}
				}
				g.mu.Unlock()
				for _, s := range expired {
					s.s.stop()
				}
			}
		}
	}()
	var once sync.Once
	return g, func() {
		once.Do(func() {
			close(done)
			g.mu.Lock()
			sessions := make([]*mmSession, 0, len(g.sessions))
			for _, s := range g.sessions {
				sessions = append(sessions, s)
			}
			g.mu.Unlock()
			for _, s := range sessions {
				s.s.stop()
			}
			for _, s := range sessions {
				<-s.finished
			}
		})
	}
}

func mmID(kind byte, n int64) string { return fmt.Sprintf("%c%025x", kind, n) }
func mmNumber(id string, kind byte) int64 {
	if len(id) != 26 || id[0] != kind {
		return 0
	}
	n, err := strconv.ParseInt(id[1:], 16, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
func mmUserID(nick string) string {
	b := sha256.Sum256([]byte(strings.ToLower(nick)))
	return "u" + hex.EncodeToString(b[:])[:25]
}
func mmJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func mmError(w http.ResponseWriter, status int, msg string) {
	mmJSON(w, status, mmObject{"id": "z228.mattermost.error", "message": msg, "detailed_error": "", "request_id": "", "status_code": status})
}
func mmDecode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if json.NewDecoder(r.Body).Decode(v) != nil {
		mmError(w, 400, "Некорректный JSON.")
		return false
	}
	return true
}
func mmString(m mmObject, key string) string { s, _ := m[key].(string); return s }
func mmMarshal(v any) string                 { b, _ := json.Marshal(v); return string(b) }

func (g *mattermost) user(nick string) mmObject {
	id := mmUserID(nick)
	g.mu.Lock()
	g.names[id] = nick
	g.mu.Unlock()
	return mmObject{"id": id, "username": nick, "nickname": nick, "first_name": "", "last_name": "", "email": "",
		"create_at": int64(1), "update_at": int64(1), "delete_at": 0, "auth_service": "", "roles": "system_user",
		"locale": "ru", "notify_props": map[string]string{"email": "false", "push": "none", "desktop": "none", "mention_keys": nick},
		"props": map[string]string{}, "timezone": map[string]string{"useAutomaticTimezone": "true", "automaticTimezone": "Europe/Moscow", "manualTimezone": ""}}
}

func (g *mattermost) users(ctx context.Context) []mmObject {
	members, err := g.h.opts.Store.Members(ctx, 10000)
	if err != nil {
		return []mmObject{}
	}
	users := make([]mmObject, 0, len(members))
	for _, m := range members {
		users = append(users, g.user(m.Nickname))
	}
	return users
}

func (g *mattermost) team() mmObject {
	return mmObject{"id": mmTeam, "name": "z228", "display_name": g.h.opts.ServerName, "description": g.h.opts.ServerSlogan,
		"type": "I", "create_at": 1, "update_at": 1, "delete_at": 0, "email": "", "allow_open_invite": false,
		"scheme_id": "", "group_constrained": false}
}
func mmTeamMember(user string) mmObject {
	return mmObject{"team_id": mmTeam, "user_id": user, "roles": "team_user", "delete_at": 0, "scheme_user": true, "scheme_admin": false, "explicit_roles": ""}
}

func (g *mattermost) channel(ch store.Channel) mmObject {
	header := ""
	if ch.Kind == "voice" {
		header = "Голосовой канал z228 — нажмите кнопку звонка, чтобы присоединиться."
	}
	name := fmt.Sprintf("channel-%d", ch.ID)
	if ch.Kind == "text" {
		channels, _ := g.h.opts.Store.Channels(context.Background())
		for _, c := range channels {
			if c.Kind == "text" {
				if c.ID == ch.ID {
					name = "town-square"
				}
				break
			}
		}
	}
	count, last, _ := g.h.opts.Store.MattermostChannelStats(context.Background(), ch.ID)
	return mmObject{"id": mmID('c', ch.ID), "team_id": mmTeam, "type": "O", "name": name,
		"display_name": ch.Name, "header": header, "purpose": "", "create_at": 1, "update_at": 1, "delete_at": 0,
		"last_post_at": last, "total_msg_count": count, "total_msg_count_root": count, "extra_update_at": 0, "creator_id": "", "scheme_id": "", "group_constrained": false, "props": mmObject{}}
}
func (ms *mmSession) channelMember(id int64) mmObject {
	ms.mu.Lock()
	last := ms.lastViewed[id]
	ms.mu.Unlock()
	read, _ := ms.g.h.opts.Store.MattermostReadCount(context.Background(), id, last)
	return mmObject{"channel_id": mmID('c', id), "user_id": mmUserID(ms.s.nickname), "roles": "channel_user",
		"last_viewed_at": last, "last_update_at": 1, "msg_count": read, "mention_count": 0, "mention_count_root": 0,
		"msg_count_root": read, "notify_props": map[string]string{"desktop": "default", "email": "default", "push": "none", "mark_unread": "all"},
		"scheme_user": true, "scheme_admin": false, "explicit_roles": ""}
}

func (g *mattermost) post(m store.Message) mmObject {
	g.user(m.Author)
	updated := m.CreatedAt
	edit := int64(0)
	if m.EditedAt != nil {
		updated = *m.EditedAt
		edit = updated
	}
	root := ""
	if m.ReplyTo != nil {
		root = mmID('p', m.ReplyTo.ID)
	}
	text := m.Text
	replies, _ := g.h.opts.Store.MattermostReplyCount(context.Background(), m.ID)
	// Существующие вложения доступны в мобильном клиенте по ссылкам; загрузка через
	// Mattermost не объявляется, пока не реализован полный FileInfo API.
	for _, a := range m.Attachments {
		text += "\n[" + strings.ReplaceAll(a.Name, "]", "") + "](" + a.URL + ")"
	}
	return mmObject{"id": mmID('p', m.ID), "channel_id": mmID('c', m.ChannelID), "user_id": mmUserID(m.Author),
		"message": text, "create_at": m.CreatedAt, "update_at": updated, "edit_at": edit, "delete_at": 0,
		"root_id": root, "original_id": "", "type": "", "props": mmObject{}, "hashtags": "", "pending_post_id": "",
		"file_ids": []string{}, "reply_count": replies, "metadata": mmObject{}}
}

func (ms *mmSession) command(ctx context.Context, m *inMsg, match func(mmObject) bool) (mmObject, error) {
	ms.commandMu.Lock()
	defer ms.commandMu.Unlock()
	select {
	case <-ms.s.done:
		return nil, errors.New("Сессия завершена. Войдите снова.")
	default:
	}
	ch := make(chan mmObject, 1)
	ms.mu.Lock()
	ms.wait = ch
	ms.match = match
	ms.mu.Unlock()
	defer func() { ms.mu.Lock(); ms.wait = nil; ms.match = nil; ms.mu.Unlock() }()
	ms.g.h.handle(ms.s, m)
	t := time.NewTimer(10 * time.Second)
	defer t.Stop()
	select {
	case result := <-ch:
		if mmString(result, "type") == "error" {
			return nil, errors.New(mmString(result, "message"))
		}
		return result, nil
	case <-ms.s.done:
		return nil, errors.New("Сессия завершена. Войдите снова.")
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-t.C:
		return nil, errors.New("Нет ответа сервера.")
	}
}

func (g *mattermost) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Login    string `json:"login_id"`
		Password string `json:"password"`
		Device   string `json:"device_id"`
	}
	if !mmDecode(w, r, &req) {
		return
	}
	g.loginMu.Lock()
	defer g.loginMu.Unlock()
	// На открытом сервере мобильная форма всё равно требует непустой пароль.
	// '-' означает вход без ключа; на закрытом сервере это обычный неверный ключ.
	if req.Password == "-" {
		req.Password = ""
	}
	nick, _ := normalizeNick(req.Login)
	// device_id бывает пустым (push выключен). Он не является доказательством
	// владения уже открытой сессией: для её замены нужен её bearer token.
	g.h.mu.Lock()
	old := g.h.byNick[strings.ToLower(nick)]
	g.h.mu.Unlock()
	if old != nil {
		current := g.authenticate(r)
		if current == nil || current.s != old {
			mmError(w, 401, "Этот ник уже занят. Выйдите из прежнего клиента или выберите другой ник.")
			return
		}
	}
	// Не раскрываем через предсказуемый clientId идентификатор внутренней /ws-сессии.
	mac := hmac.New(sha256.New, []byte(g.clientSecret))
	_, _ = mac.Write([]byte("z228-mattermost\x00" + strings.ToLower(nick) + "\x00" + req.Device + "\x00" + strings.TrimSpace(req.Password)))
	clientID := hex.EncodeToString(mac.Sum(nil))
	s := &session{hub: g.h, out: make(chan []byte, 512), done: make(chan struct{}), closing: make(chan struct{}), ip: clientIP(r)}
	if !g.h.register(s, &inMsg{Nickname: req.Login, Password: req.Password, ClientID: clientID}) {
		var result mmObject
		select {
		case b := <-s.out:
			_ = json.Unmarshal(b, &result)
		default:
		}
		s.stop()
		mmError(w, 401, mmString(result, "message"))
		return
	}
	ms := &mmSession{g: g, s: s, token: randomHex(32), expires: time.Now().Add(30 * 24 * time.Hour), sockets: map[*mmSocket]bool{}, preferences: []mmObject{}, lastViewed: map[int64]int64{}, previousCalls: map[string]string{}, finished: make(chan struct{})}
	g.mu.Lock()
	g.sessions[ms.token] = ms
	g.mu.Unlock()
	go ms.pump()
	w.Header().Set("Token", ms.token)
	mmJSON(w, 200, g.user(s.nickname))
}

func (g *mattermost) authenticate(r *http.Request) *mmSession {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if token == "" {
		if c, err := r.Cookie("MMAUTHTOKEN"); err == nil {
			token = c.Value
		}
	}
	g.mu.Lock()
	ms := g.sessions[token]
	g.mu.Unlock()
	if ms == nil || time.Now().After(ms.expires) {
		return nil
	}
	select {
	case <-ms.s.done:
		return nil
	default:
	}
	return ms
}

func (ms *mmSession) pump() {
	defer func() {
		defer close(ms.finished)
		ms.s.stop()
		ms.g.h.unregister(ms.s)
		ms.g.mu.Lock()
		delete(ms.g.sessions, ms.token)
		ms.g.mu.Unlock()
		ms.mu.Lock()
		for ws := range ms.sockets {
			ws.close()
		}
		ms.mu.Unlock()
	}()
	for {
		select {
		case <-ms.s.done:
			return
		case <-ms.s.closing:
			return
		case b := <-ms.s.out:
			var m mmObject
			if json.Unmarshal(b, &m) != nil {
				continue
			}
			ms.mu.Lock()
			if ms.wait != nil && (mmString(m, "type") == "error" || ms.match(m)) {
				select {
				case ms.wait <- m:
				default:
				}
			}
			ms.mu.Unlock()
			ms.event(m)
		}
	}
}

// События получаем через обычную очередь Hub: ACL личных сообщений сохраняются.
func (ms *mmSession) event(m mmObject) {
	switch mmString(m, "type") {
	case "message", "message-update":
		var msg store.Message
		if json.Unmarshal([]byte(mmMarshal(m["message"])), &msg) != nil {
			return
		}
		post := ms.g.post(msg)
		post["pending_post_id"] = mmString(m, "nonce")
		event := "posted"
		if mmString(m, "type") == "message-update" {
			event = "post_edited"
		}
		ms.emit(event, mmObject{"post": mmMarshal(post), "channel_type": "O", "sender_name": msg.Author, "team_id": mmTeam, "mentions": "[]"}, mmID('c', msg.ChannelID))
	case "message-delete":
		id, _ := m["id"].(float64)
		cid, _ := m["channelId"].(float64)
		ms.emit("post_deleted", mmObject{"post": mmMarshal(mmObject{"id": mmID('p', int64(id)), "channel_id": mmID('c', int64(cid)), "delete_at": time.Now().UnixMilli()})}, mmID('c', int64(cid)))
	case "typing":
		id, _ := m["channelId"].(float64)
		ms.emit("typing", mmObject{"user_id": mmUserID(mmString(m, "nickname")), "parent_id": ""}, mmID('c', int64(id)))
	case "presence":
		ms.presence(m)
	case "channels":
		var channels []store.Channel
		_ = json.Unmarshal([]byte(mmMarshal(m["channels"])), &channels)
		for _, ch := range channels {
			ms.emit("channel_updated", mmObject{"channel": mmMarshal(ms.g.channel(ch))}, mmID('c', ch.ID))
		}
	case "rtc-offer", "rtc-answer", "rtc-candidate":
		ms.signal(m)
	case "voice-left":
		ms.mu.Lock()
		ws := ms.call
		ms.mu.Unlock()
		if ws != nil {
			ws.event(mmCalls+"error", mmObject{"connID": ws.id, "message": "Голосовое соединение завершено. Подключитесь снова."}, "")
		}
	}
}

func (ms *mmSession) emit(event string, data mmObject, channel string) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	for ws := range ms.sockets {
		ws.event(event, data, channel)
	}
}
