// Package app — WebSocket-протокол: сессии, присутствие, чат, голос (через SFU) и админка.
package app

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/gorilla/websocket"
	"github.com/pion/webrtc/v4"

	"zalupa228local/internal/sfu"
	"zalupa228local/internal/store"
)

type Options struct {
	Store          *store.Store
	SFU            *sfu.SFU
	ServerName     string
	ServerSlogan   string
	ServerPassword string
	AdminPassword  string
	UploadDir      string
	MaxUploadBytes int64
	DataDir        string // для резервных копий
	HTTPSPort      int    // для строки-приглашения десктопа, если админка открыта по HTTP
}

type Hub struct {
	opts                    Options
	featureMu               sync.Mutex
	channelCreateRestricted atomic.Bool
	accountMu               sync.RWMutex
	passwordSlots           chan struct{}

	channelBroadcastMu sync.Mutex
	// voiceMu serializes voice transitions and protects live room state. Acquire it before mu.
	voiceMu              sync.Mutex
	nextTemporaryVoiceID int64
	temporaryVoice       map[int64]temporaryVoiceRoom
	voiceLocks           map[int64]string

	mu       sync.Mutex
	sessions map[string]*session // по id сессии
	audioBy  map[string]sfu.AudioMode
	guard    *guard // защита от перебора ключа и пароля админа
	certSPKI string // отпечаток ключа TLS-сертификата для десктоп-приложения ("" — не нужен)
	ai       *aiState
}

// SetCertSPKI задаёт отпечаток SPKI сертификата сервера (вызывается до приёма соединений).
func (h *Hub) SetCertSPKI(pin string) {
	h.mu.Lock()
	h.certSPKI = pin
	h.mu.Unlock()
}

func NewHub(opts Options) *Hub {
	h := &Hub{opts: opts, sessions: map[string]*session{}, audioBy: map[string]sfu.AudioMode{}, guard: newGuard(), ai: newAIState()}
	h.loadChannelCreatePolicy()
	h.passwordSlots = make(chan struct{}, 4)
	go h.voiceTouchLoop()
	return h
}

type session struct {
	hub             *Hub
	id              string
	clientID        string
	nickname        string
	mediaToken      string
	accountToken    string
	accountVerified bool
	conn            *websocket.Conn
	out             chan []byte
	done            chan struct{}
	closing         chan struct{} // закрыть соединение, дописав очередь (отказ во входе, кик)
	closeReq        sync.Once
	stopOnce        sync.Once

	// под hub.mu
	admin        bool
	voiceChannel int64
	muted        bool
	deafened     bool
	screen       bool
	camera       bool
	audioMode    sfu.AudioMode
	qRTT         int     // качество связи с сервером по словам клиента: пинг, мс (-1 — нет данных)
	qLoss        float64 // потери пакетов, %
	qJitter      int
	qAt          time.Time
	peer         *sfu.Peer
	joinID       string // id текущего входа в голос; сигналинг со старым id игнорируется
	vsID         int64  // идущая запись статистики голоса (0 — нет)
	vsCh         int64  // канал этой записи

	// антиспам (только из read-горутины)
	bucket     float64
	bucketTime time.Time

	ip         string
	inviteCode string // по какому ключу-приглашению вошёл ("" — общий ключ или сервер открыт)
}

type inMsg struct {
	Type            string                   `json:"type"`
	Nickname        string                   `json:"nickname"`
	ClientID        string                   `json:"clientId"`
	Password        string                   `json:"password"`
	AccountPassword string                   `json:"accountPassword"`
	RegisterAccount bool                     `json:"registerAccount"`
	SetupPassword   bool                     `json:"setupPassword"`
	AccountToken    string                   `json:"accountToken"`
	AdminToken      string                   `json:"adminToken"`
	ChannelID       int64                    `json:"channelId"`
	Before          int64                    `json:"before"`
	ID              int64                    `json:"id"`
	Text            string                   `json:"text"`
	ReplyTo         int64                    `json:"replyTo"`
	Attachments     []store.Attachment       `json:"attachments"`
	Emoji           string                   `json:"emoji"`
	Nonce           string                   `json:"nonce"`
	Kind            string                   `json:"kind"`
	Name            string                   `json:"name"`
	Dir             int                      `json:"dir"`
	SessionID       string                   `json:"sessionId"`
	JoinID          string                   `json:"joinId"`
	VoiceLimit      *int                     `json:"voiceLimit"`
	Keys            []string                 `json:"keys"`
	RequiredRoleID  int64                    `json:"requiredRoleId"`
	ChannelIDs      []int64                  `json:"channelIds"`
	RoleIDs         []int64                  `json:"roleIds"`
	FolderID        int64                    `json:"folderId"`
	Rtt             *float64                 `json:"rtt"`
	Loss            *float64                 `json:"loss"`
	Jitter          *float64                 `json:"jitter"`
	Muted           *bool                    `json:"muted"`
	Deafened        *bool                    `json:"deafened"`
	Screen          *bool                    `json:"screen"`
	Camera          *bool                    `json:"camera"`
	Value           bool                     `json:"value"`
	SDP             string                   `json:"sdp"`
	Candidate       *webrtc.ICECandidateInit `json:"candidate"`
	T               float64                  `json:"t"`
	MaxUses         int                      `json:"maxUses"` // ключ: сколько людей могут войти (1 — разовый)
	TTL             int64                    `json:"ttl"`     // ключ: срок действия, секунды (0 — бессрочный)
	Option          int                      `json:"option"`  // опрос: номер варианта
	URL             string                   `json:"url"`     // ИИ для картинок: адрес OpenAI-совместимого API
	Model           string                   `json:"model"`
}

type userView struct {
	ID           string   `json:"id"`
	Nickname     string   `json:"nickname"`
	VoiceChannel int64    `json:"voiceChannelId"`
	Muted        bool     `json:"muted"`
	Deafened     bool     `json:"deafened"`
	Screen       bool     `json:"screen"`
	Camera       bool     `json:"camera"`
	Admin        bool     `json:"admin"`
	ServerMuted  bool     `json:"serverMuted"`
	ServerHum    bool     `json:"serverHum"`
	Quality      *quality `json:"quality,omitempty"`
}

type quality struct {
	RTT    int     `json:"rtt"`
	Loss   float64 `json:"loss"`
	Jitter int     `json:"jitter"`
}

func (s *session) qualityLocked() *quality {
	if s.voiceChannel == 0 || s.qAt.IsZero() || time.Since(s.qAt) > 30*time.Second {
		return nil
	}
	return &quality{RTT: s.qRTT, Loss: s.qLoss, Jitter: s.qJitter}
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
}

const (
	pingEvery   = 25 * time.Second
	readTimeout = 70 * time.Second
	maxText     = 4000
)

func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s := &session{hub: h, conn: conn, out: make(chan []byte, 512), done: make(chan struct{}), closing: make(chan struct{}), ip: clientIP(r)}
	go s.writeLoop()
	s.readLoop()
}

func (s *session) writeLoop() {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case b := <-s.out:
			_ = s.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := s.conn.WriteMessage(websocket.TextMessage, b); err != nil {
				s.stop()
				return
			}
		case <-t.C:
			if err := s.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
				s.stop()
				return
			}
		case <-s.closing:
			// дописываем всё, что успели поставить в очередь (например, причину отказа), и закрываемся
			for {
				select {
				case b := <-s.out:
					_ = s.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
					if err := s.conn.WriteMessage(websocket.TextMessage, b); err != nil {
						s.stop()
						return
					}
					continue
				default:
				}
				break
			}
			_ = s.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(2*time.Second))
			s.stop()
			return
		}
	}
}

// closeAfterFlush закрывает соединение после отправки уже поставленных в очередь сообщений и ждёт этого.
func (s *session) closeAfterFlush() {
	s.requestClose()
	<-s.done
}

// requestClose — то же без ожидания; если клиент не читает, через 3 с рвём соединение.
func (s *session) requestClose() {
	s.closeReq.Do(func() {
		close(s.closing)
		go func() {
			select {
			case <-s.done:
			case <-time.After(3 * time.Second):
				s.stop()
			}
		}()
	})
}

func (s *session) stop() {
	s.stopOnce.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

func (s *session) sendRaw(b []byte) {
	select {
	case <-s.done:
	case s.out <- b:
	default:
		log.Printf("ws %s: клиент не успевает читать, отключаем", s.nickname)
		s.stop()
	}
}

func (s *session) send(typ string, payload map[string]any) {
	s.sendRaw(encode(typ, payload))
}

func (s *session) sendError(msg string) {
	s.send("error", map[string]any{"message": msg})
}

func encode(typ string, payload map[string]any) []byte {
	if payload == nil {
		payload = map[string]any{}
	}
	payload["type"] = typ
	b, _ := json.Marshal(payload)
	return b
}

func (s *session) readLoop() {
	defer func() {
		s.stop()
		s.hub.unregister(s)
	}()
	s.conn.SetReadLimit(1 << 20)
	_ = s.conn.SetReadDeadline(time.Now().Add(readTimeout))
	s.conn.SetPongHandler(func(string) error {
		return s.conn.SetReadDeadline(time.Now().Add(readTimeout))
	})

	registered := false
	for {
		_, raw, err := s.conn.ReadMessage()
		if err != nil {
			return
		}
		_ = s.conn.SetReadDeadline(time.Now().Add(readTimeout))
		var m inMsg
		if err := json.Unmarshal(raw, &m); err != nil {
			s.sendError("Некорректный JSON.")
			continue
		}
		if !registered {
			if m.Type != "hello" {
				s.sendError("Сначала hello.")
				continue
			}
			if !s.hub.register(s, &m) {
				s.closeAfterFlush()
				return
			}
			registered = true
			continue
		}
		s.hub.handle(s, &m)
	}
}

// ---------- регистрация ----------

var nickBad = regexp.MustCompile(`[\x00-\x1f\x7f<>]`)

func normalizeNick(n string) (string, bool) {
	n = strings.Join(strings.Fields(n), " ")
	if n == "" || len([]rune(n)) > 32 || nickBad.MatchString(n) || strings.EqualFold(n, botNick) {
		return "", false
	}
	return n, true
}

func (h *Hub) register(s *session, m *inMsg) bool {
	ctx := context.Background()
	clientID := strings.TrimSpace(m.ClientID)
	if len(clientID) < 8 || len(clientID) > 64 {
		s.send("hello-rejected", map[string]any{"reason": "client", "message": "Некорректный clientId."})
		return false
	}
	var nick, token, message, newHash string
	var verified bool
	if m.RegisterAccount || m.SetupPassword {
		h.accountMu.Lock()
		defer h.accountMu.Unlock()
	} else {
		h.accountMu.RLock()
		defer h.accountMu.RUnlock()
	}
	if m.RegisterAccount {
		var ok bool
		nick, ok = normalizeNick(m.Nickname)
		if !ok {
			s.send("hello-rejected", map[string]any{"reason": "nickname", "message": "Ник должен содержать от 1 до 32 символов."})
			return false
		}
		newHash, message = h.registrationPassword(ctx, s, nick, m.AccountPassword)
		verified = newHash != ""
	} else {
		nick, token, verified, message = h.accountLogin(ctx, s, m)
	}
	if message != "" {
		if message == passwordPrompt {
			s.send("hello-rejected", map[string]any{"reason": "enter-password", "message": message})
			return false
		}
		s.send("hello-rejected", map[string]any{"reason": "account", "message": message})
		return false
	}
	adminByToken := h.opts.AdminPassword != "" && hmac.Equal([]byte(m.AdminToken), []byte(h.adminToken(clientID, nick)))
	banDevice := clientID
	if adminByToken {
		banDevice = ""
	}
	if banned, err := h.opts.Store.IsBanned(ctx, nick, banDevice); err != nil || banned {
		s.send("hello-rejected", map[string]any{"reason": "banned", "message": "Вы забанены на этом сервере."})
		return false
	}
	if !verified {
		owner, err := h.opts.Store.AdmissionDevice(ctx, nick)
		real, known, memberErr := h.opts.Store.MemberNick(ctx, nick)
		if err != nil || memberErr != nil {
			s.send("hello-rejected", map[string]any{"reason": "account", "message": "Не удалось проверить аккаунт."})
			return false
		}
		if owner == "" && !known {
			s.send("hello-rejected", map[string]any{"reason": "unknown-account", "message": "Такого аккаунта нет. Проверьте ник или зарегистрируйтесь."})
			return false
		}
		if owner == "" && !adminByToken {
			s.send("hello-rejected", map[string]any{"reason": "device", "message": "У этого ника нет привязанного устройства. Попросите администратора задать пароль."})
			return false
		}
		if owner != "" && owner != clientID {
			s.send("hello-rejected", map[string]any{"reason": "device", "message": "Создайте пароль на устройстве первого входа или попросите администратора задать его."})
			return false
		}
		if !m.SetupPassword {
			s.send("hello-rejected", map[string]any{"reason": "setup-password", "message": "Теперь пароль обязателен. Обновите страницу, чтобы создать его."})
			return false
		}
		if known {
			nick = real
		}
		newHash, message = h.newPasswordHash(s, m.AccountPassword)
		if message != "" {
			s.send("hello-rejected", map[string]any{"reason": "account", "message": message})
			return false
		}
	}
	replaced, ok := h.admitSession(ctx, s, m, clientID, nick, token, newHash, adminByToken)
	if !ok {
		return false
	}

	for _, old := range replaced {
		old.send("replaced", map[string]any{"message": "Вы подключились из другой вкладки."})
		h.dropSession(old)
	}

	roles, userRoles, err := h.opts.Store.Roles(context.Background())
	if err != nil {
		log.Printf("roles: %v", err)
	}
	avatars, err := h.opts.Store.Avatars(context.Background())
	if err != nil {
		log.Printf("avatars: %v", err)
	}
	bannerImages, err := h.opts.Store.BannerImages(ctx)
	if err != nil {
		log.Printf("banner images: %v", err)
	}
	bannerColors, err := h.opts.Store.BannerColors(ctx)
	if err != nil {
		log.Printf("banner colors: %v", err)
	}
	seen, err := h.opts.Store.Seen(ctx, nick)
	if err != nil {
		log.Printf("members: %v", err)
	}
	members, _ := h.opts.Store.Members(ctx, -1)
	dms, _ := h.opts.Store.DMsOf(ctx, nick)
	h.channelBroadcastMu.Lock()
	channels, voiceMetadata, err := h.channelState(ctx)
	if err != nil {
		log.Printf("channels: %v", err)
	}
	h.mu.Lock()
	users := h.usersLocked()
	isAdmin := s.admin
	h.mu.Unlock()
	folders, _ := h.opts.Store.Folders(ctx)
	visible := h.visibleChannels(ctx, s, channels)
	ready := map[string]any{
		"sessionId":               s.id,
		"nickname":                nick,
		"admin":                   isAdmin,
		"server":                  map[string]any{"name": h.opts.ServerName, "slogan": h.opts.ServerSlogan},
		"channels":                channelViews(visible, voiceMetadata),
		"folders":                 h.visibleChannels(ctx, s, folders),
		"users":                   h.visiblePresence(ctx, s, users, channels),
		"maxUploadBytes":          h.opts.MaxUploadBytes,
		"channelCreateRestricted": h.channelCreateRestricted.Load(),
		"mediaToken":              s.mediaToken,
		"avatars":                 avatars,
		"bannerImages":            bannerImages,
		"bannerColors":            bannerColors,
		"roles":                   roles,
		"userRoles":               userRoles,
		"members":                 members,
		"dms":                     dms,
		"bot":                     botNick,
		"perms":                   allPerms,
		"accountToken":            s.accountToken,
		"offerRecap":              offerYearRecap(time.Now()),
	}
	h.addLabelVisibility(s, ready, roles, userRoles, visible)
	s.send("ready", ready)
	h.channelBroadcastMu.Unlock()
	log.Printf("+ %s", nick)
	h.broadcastPresence()
	if seen.Nickname != "" {
		h.broadcast("member", map[string]any{"member": seen}, s)
	}
	return true
}

func (h *Hub) admitSession(ctx context.Context, s *session, m *inMsg, clientID, nick, token, newHash string, adminByToken bool) ([]*session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var replaced []*session
	for _, current := range h.sessionsForNickLocked(nick) {
		if m.RegisterAccount {
			s.send("hello-rejected", map[string]any{"reason": "nickname-taken", "message": "Этот ник уже занят."})
			return nil, false
		}
		if current.clientID == clientID || (token != "" && current.accountToken == token) {
			replaced = append(replaced, current)
		}
	}
	inviteCode := ""
	keyAccepted := false
	admitted, accessErr := h.opts.Store.HasInviteAccess(ctx, clientID, nick, true)
	if accessErr != nil {
		s.send("hello-rejected", map[string]any{"reason": "key", "message": "Не удалось проверить доступ к серверу."})
		return nil, false
	}

	if !adminByToken && !admitted && h.accessRequired(ctx) {
		if h.guard.blocked(s.ip) {
			s.send("hello-rejected", map[string]any{"reason": "key", "message": "Слишком много неверных попыток. Попробуйте через 15 минут."})
			return nil, false
		}
		code, msg := h.checkKey(ctx, m.Password, clientID, nick, true)
		if msg != "" {
			if strings.TrimSpace(m.Password) == "" {
				msg = "Сервер закрыт: нужен ключ доступа. Попросите у админа ссылку-приглашение."
			} else if msg == msgBadKey {
				if h.guard.fail(s.ip) {
					log.Printf("отказ входа (%s): перебор ключа — IP заблокирован на 15 минут", s.ip)
				} else {
					log.Printf("отказ входа (%s): неверный ключ доступа", s.ip)
				}
			} else {
				log.Printf("отказ входа (%s, %s): %s", s.ip, nick, msg)
			}
			s.send("hello-rejected", map[string]any{"reason": "key", "message": msg})
			return nil, false
		}
		inviteCode = code
		keyAccepted = true
	}
	if token == "" && newHash == "" {
		token = randomHex(32)
		if err := h.opts.Store.AddAccountSession(ctx, nick, token, time.Now().Add(accountSessionTTL)); err != nil {
			s.send("hello-rejected", map[string]any{"reason": "account", "message": "Не удалось сохранить вход."})
			return nil, false
		}
	}

	admissionDevice := ""
	if keyAccepted {
		admissionDevice = clientID
	}
	if newHash != "" {
		token = randomHex(32)
		if err := h.opts.Store.CreatePasswordAccount(ctx, nick, newHash, token, time.Now().Add(accountSessionTTL), admitted || keyAccepted, admissionDevice, inviteCode); err != nil {
			log.Printf("create account: %v", err)
			s.send("hello-rejected", map[string]any{"reason": "account", "message": "Не удалось создать аккаунт."})
			return nil, false
		}
	} else if keyAccepted || admitted {
		if err := h.opts.Store.GrantInviteAccess(ctx, clientID, nick, inviteCode, true, keyAccepted); err != nil {
			s.send("hello-rejected", map[string]any{"reason": "key", "message": "Не удалось сохранить доступ к серверу."})
			return nil, false
		}
	}
	s.id = randomHex(12)
	s.inviteCode = inviteCode
	s.clientID = clientID
	s.nickname = nick
	s.admin = adminByToken
	s.accountToken = token
	s.accountVerified = token != ""
	s.audioMode = h.audioBy[strings.ToLower(nick)]
	s.mediaToken = randomHex(24)
	h.sessions[s.id] = s
	return replaced, true
}

func (h *Hub) dropSession(s *session) {
	h.voiceMu.Lock()
	h.mu.Lock()
	h.removeLocked(s)
	h.mu.Unlock()
	channelsChanged := h.leaveVoiceLocked(s)
	h.voiceMu.Unlock()
	s.requestClose()
	if channelsChanged {
		h.broadcastChannels()
	}
}

func (h *Hub) removeLocked(s *session) bool {
	if h.sessions[s.id] != s {
		return false
	}
	delete(h.sessions, s.id)
	return true
}

func (h *Hub) sessionsForNickLocked(nick string) []*session {
	var matches []*session
	key := strings.ToLower(nick)
	for _, current := range h.sessions {
		if strings.ToLower(current.nickname) == key {
			matches = append(matches, current)
		}
	}
	return matches
}

func (h *Hub) unregister(s *session) {
	h.accountMu.RLock()
	defer h.accountMu.RUnlock()
	h.voiceMu.Lock()
	h.mu.Lock()
	removed := h.removeLocked(s)
	h.mu.Unlock()
	channelsChanged := h.leaveVoiceLocked(s)
	h.voiceMu.Unlock()
	if removed && s.nickname != "" {
		if seen, err := h.opts.Store.Seen(context.Background(), s.nickname); err == nil {
			h.broadcast("member", map[string]any{"member": seen}, nil)
		}
	}
	if removed {
		log.Printf("- %s", s.nickname)
		h.publishVoiceChange(channelsChanged)
	}
}

func (h *Hub) adminToken(clientID, nick string) string {
	mac := hmac.New(sha256.New, []byte(h.opts.AdminPassword))
	mac.Write([]byte("z228-admin:" + clientID + ":" + strings.ToLower(nick)))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Hub) usersLocked() []userView {
	out := make([]userView, 0, len(h.sessions))
	for _, s := range h.sessions {
		out = append(out, userView{
			ID: s.id, Nickname: s.nickname, VoiceChannel: s.voiceChannel,
			Muted: s.muted, Deafened: s.deafened, Screen: s.screen, Camera: s.camera, Admin: s.admin,
			ServerMuted: s.audioMode == sfu.AudioMuted, ServerHum: s.audioMode == sfu.AudioHum, Quality: s.qualityLocked(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Nickname) < strings.ToLower(out[j].Nickname) })
	return out
}

func (h *Hub) broadcast(typ string, payload map[string]any, except *session) {
	b := encode(typ, payload)
	for _, s := range h.sessionList(except) {
		s.sendRaw(b)
	}
}

func (h *Hub) broadcastPresence() {
	h.channelBroadcastMu.Lock()
	defer h.channelBroadcastMu.Unlock()
	h.broadcastPresenceLocked()
}

func (h *Hub) broadcastPresenceLocked() {
	ctx := context.Background()
	channels, _, _ := h.channelState(ctx)
	h.mu.Lock()
	users := h.usersLocked()
	h.mu.Unlock()
	for _, s := range h.sessionList(nil) {
		s.send("presence", map[string]any{"users": h.visiblePresence(ctx, s, users, channels)})
	}
}

func (h *Hub) broadcastChannels() {
	h.channelBroadcastMu.Lock()
	defer h.channelBroadcastMu.Unlock()
	ctx := context.Background()
	channels, voiceMetadata, err := h.channelState(ctx)
	if err != nil {
		log.Printf("channels: %v", err)
		return
	}
	folders, err := h.opts.Store.Folders(ctx)
	if err != nil {
		log.Printf("folders: %v", err)
		return
	}
	roles, assignments, err := h.opts.Store.Roles(ctx)
	if err != nil {
		log.Printf("label visibility: %v", err)
	}
	for _, s := range h.sessionList(nil) {
		visible := h.visibleChannels(ctx, s, channels)
		payload := map[string]any{"channels": channelViews(visible, voiceMetadata), "folders": h.visibleChannels(ctx, s, folders)}
		h.addLabelVisibility(s, payload, roles, assignments, visible)
		s.send("channels", payload)
		h.mu.Lock()
		room := s.voiceChannel
		h.mu.Unlock()
		if room != 0 && !hasChannel(visible, room) {
			h.disconnectUnavailableVoice(s)
		}
	}
	h.broadcastPresenceLocked()
}

func hasChannel(list []store.Channel, id int64) bool {
	for _, ch := range list {
		if ch.ID == id {
			return true
		}
	}
	return false
}

// ---------- обработка сообщений ----------

func (s *session) allow(cost float64) bool {
	const rate, burst = 2.0, 12.0 // 2 действия в секунду, всплеск до 12
	now := time.Now()
	if s.bucketTime.IsZero() {
		s.bucket = burst
	} else {
		s.bucket = min(burst, s.bucket+now.Sub(s.bucketTime).Seconds()*rate)
	}
	s.bucketTime = now
	if s.bucket < cost {
		return false
	}
	s.bucket -= cost
	return true
}

func (h *Hub) handle(s *session, m *inMsg) {
	ctx := context.Background()
	st := h.opts.Store

	switch m.Type {
	case "ping":
		s.send("pong", map[string]any{"t": m.T})
	case "account-password-change":
		h.changeOwnPassword(s, m)
	case "account-logout":
		h.mu.Lock()
		token := s.accountToken
		h.mu.Unlock()
		_ = st.DeleteAccountSession(ctx, token)
		s.closeAfterFlush()

	case "history":
		if _, ok := h.channelAccess(ctx, s, m.ChannelID); !ok {
			s.sendError("Канал не найден.")
			return
		}
		msgs, more, err := st.History(ctx, m.ChannelID, m.Before, 50)
		if err != nil {
			log.Printf("history: %v", err)
			s.sendError("Не удалось загрузить историю.")
			return
		}
		s.send("history", map[string]any{"channelId": m.ChannelID, "before": m.Before, "messages": msgs, "hasMore": more})

	case "send":
		if !s.allow(1) {
			s.sendError("Слишком часто, подождите немного.")
			return
		}
		_, ok := h.channelAccess(ctx, s, m.ChannelID)
		if !ok {
			s.sendError("Канал не найден.")
			return
		}
		text := clampText(m.Text)
		atts := h.validAttachments(ctx, s, m.ChannelID, m.Attachments)
		if strings.TrimSpace(text) == "" && len(atts) == 0 {
			return
		}
		msg, err := st.CreateMessage(ctx, m.ChannelID, s.nickname, text, m.ReplyTo, atts)
		if err != nil {
			log.Printf("send: %v", err)
			s.sendError("Не удалось отправить сообщение.")
			return
		}
		h.broadcastIn(msg.ChannelID, "message", map[string]any{"message": msg, "nonce": m.Nonce, "from": s.id}, nil)
		h.fetchEmbeds(msg)
		h.maybeAI(s, msg)

	case "edit":
		orig, err := st.Message(ctx, m.ID)
		if err != nil {
			s.sendError("Сообщение не найдено.")
			return
		}
		if _, ok := h.channelAccess(ctx, s, orig.ChannelID); !ok {
			s.sendError("Сообщение не найдено.")
			return
		}
		msg, err := st.EditMessage(ctx, m.ID, s.nickname, clampText(m.Text))
		if err != nil {
			s.sendError(storeErr(err, "Не удалось изменить сообщение."))
			return
		}
		h.broadcastIn(msg.ChannelID, "message-update", map[string]any{"message": msg}, nil)
		h.fetchEmbeds(msg)

	case "delete":
		orig, err := st.Message(ctx, m.ID)
		if err != nil {
			s.sendError(storeErr(err, "Не удалось удалить сообщение."))
			return
		}
		ch, ok := h.channelAccess(ctx, s, orig.ChannelID)
		if !ok {
			s.sendError("Сообщение не найдено.")
			return
		}
		// в ЛС чужие сообщения не удаляет никто; в каналах — модераторы с правом «Удалять сообщения»
		force := ch.Kind != "dm" && orig.Author != s.nickname && h.can(s, PermMessages)
		msg, err := st.DeleteMessage(ctx, m.ID, s.nickname, force)
		if err != nil {
			s.sendError(storeErr(err, "Не удалось удалить сообщение."))
			return
		}
		h.broadcastIn(msg.ChannelID, "message-delete", map[string]any{"id": msg.ID, "channelId": msg.ChannelID}, nil)

	case "react":
		emoji := strings.TrimSpace(m.Emoji)
		if emoji == "" || len(emoji) > 32 || !s.allow(0.5) {
			return
		}
		orig, err := st.Message(ctx, m.ID)
		if err != nil {
			s.sendError(storeErr(err, "Не удалось поставить реакцию."))
			return
		}
		_, ok := h.channelAccess(ctx, s, orig.ChannelID)
		if !ok {
			s.sendError("Канал не найден.")
			return
		}
		msg, err := st.ToggleReaction(ctx, m.ID, emoji, s.nickname)
		if err != nil {
			s.sendError(storeErr(err, "Не удалось поставить реакцию."))
			return
		}
		h.broadcastIn(msg.ChannelID, "message-update", map[string]any{"message": msg}, nil)

	case "set-banner-color":
		if !s.allow(1) {
			s.sendError("Слишком часто, подождите немного.")
			return
		}
		h.mu.Lock()
		verified := h.sessions[s.id] == s && s.accountVerified
		h.mu.Unlock()
		if !verified || (m.Text != "" && !hexColor.MatchString(m.Text)) {
			s.sendError("Не удалось изменить цвет фона.")
			return
		}
		if err := st.SetBannerColor(ctx, s.nickname, m.Text); err != nil {
			s.sendError("Не удалось сохранить цвет фона.")
			return
		}
		h.broadcast("banner-color", map[string]any{"nickname": strings.ToLower(s.nickname), "color": m.Text}, nil)
	case "set-avatar", "set-banner":
		if !s.allow(2) {
			s.sendError("Слишком часто, подождите немного.")
			return
		}
		url := strings.TrimSpace(m.Text)
		if url != "" {
			ok := uploadURL.MatchString(url) && strings.HasPrefix(mimeForExt(filepath.Ext(url)), "image/")
			if ok {
				_, err := os.Stat(filepath.Join(h.opts.UploadDir, filepath.Base(url)))
				ok = err == nil && h.canAttach(ctx, s, url, 0)
			}
			if !ok {
				s.sendError("Не удалось установить изображение. Выберите PNG, JPEG, GIF или WebP.")
				return
			}
		}
		if m.Type == "set-banner" {
			if err := st.SetBannerImage(ctx, s.nickname, url); err != nil {
				s.sendError("Не удалось сохранить баннер.")
				return
			}
			h.broadcast("banner", map[string]any{"nickname": strings.ToLower(s.nickname), "url": url}, nil)
			return
		}
		if err := st.SetAvatar(ctx, s.nickname, url); err != nil {
			log.Printf("avatar: %v", err)
			s.sendError("Не удалось сохранить аватарку.")
			return
		}
		h.broadcast("avatar", map[string]any{"nickname": strings.ToLower(s.nickname), "url": url}, nil)

	case "client-diag":
		// браузер сообщает, почему у него не запускается голос (UA, наличие WebRTC и т.п.)
		if s.allow(3) {
			d := m.Text
			if len(d) > 2000 {
				d = d[:2000]
			}
			log.Printf("диагностика %s: %s", s.nickname, d)
		}

	case "voice-quality":
		// клиент раз в несколько секунд сообщает пинг и потери до сервера — показываем всем
		h.mu.Lock()
		if s.voiceChannel == 0 || time.Since(s.qAt) < 2*time.Second || m.Rtt == nil {
			h.mu.Unlock()
			return
		}
		s.qRTT = clampInt(int(*m.Rtt), 0, 10000)
		s.qLoss = 0
		if m.Loss != nil {
			s.qLoss = float64(clampInt(int(*m.Loss*10), 0, 1000)) / 10
		}
		s.qJitter = 0
		if m.Jitter != nil {
			s.qJitter = clampInt(int(*m.Jitter), 0, 10000)
		}
		s.qAt = time.Now()
		q := s.qualityLocked()
		h.mu.Unlock()
		h.broadcast("quality", map[string]any{"userId": s.id, "quality": q}, nil)

	case "typing":
		if _, ok := h.channelAccess(ctx, s, m.ChannelID); ok {
			h.broadcastIn(m.ChannelID, "typing", map[string]any{"channelId": m.ChannelID, "userId": s.id, "nickname": s.nickname}, s)
		}

	case "dm-open":
		h.openDM(s, m)
	case "voice-invite":
		h.inviteToVoice(s, m)

	case "pin", "pins", "poll-create", "poll-vote", "search":
		h.handleMsgExtra(s, m)

	case "year-recap":
		h.sendYearRecap(s)

	case "voice-stats":
		if !h.can(s, PermAdmin) {
			s.sendError("Статистика доступна администраторам.")
			return
		}
		h.sendVoiceStats(s, m.TTL)

	case "dms":
		h.sendDMs(strings.ToLower(s.nickname))

	case "voice-join", "voice-temp-create":
		h.voiceJoin(s, m)

	case "voice-leave":
		h.voiceLeave(s, m.JoinID)

	case "voice-set-limit":
		h.setVoiceLimit(s, m)

	case "voice-lock":
		h.setVoiceLock(s, m)

	case "voice-state":
		h.mu.Lock()
		if m.Muted != nil {
			s.muted = *m.Muted
		}
		if m.Deafened != nil {
			s.deafened = *m.Deafened
		}
		if s.peer != nil {
			s.peer.SetMicOff(s.muted || s.deafened)
		}
		if m.Screen != nil {
			s.screen = *m.Screen && s.voiceChannel != 0
		}
		if m.Camera != nil {
			s.camera = *m.Camera && s.voiceChannel != 0
		}
		h.mu.Unlock()
		h.broadcastPresence()

	case "video-subscribe":
		// какие трансляции/камеры клиент сейчас показывает — остальное видео ему не шлём
		h.mu.Lock()
		peer := s.peer
		if m.JoinID != s.joinID {
			peer = nil
		}
		h.mu.Unlock()
		if peer != nil {
			peer.SetWantedVideo(m.Keys)
		}

	case "rtc-answer":
		h.mu.Lock()
		peer := s.peer
		if m.JoinID != s.joinID {
			peer = nil // ответ от прошлого входа в голос
		}
		h.mu.Unlock()
		if peer != nil {
			if err := peer.HandleAnswer(m.SDP); err != nil {
				log.Printf("RTC %s: answer: %v", s.nickname, err)
			}
		}

	case "rtc-restart":
		// клиент сменил сеть (VPN, Wi-Fi) или голос отвалился — перезапуск ICE без выхода из канала
		h.mu.Lock()
		peer := s.peer
		if m.JoinID != s.joinID {
			peer = nil
		}
		h.mu.Unlock()
		if peer != nil {
			peer.RestartICE()
		}

	case "rtc-candidate":
		h.mu.Lock()
		peer := s.peer
		if m.JoinID != s.joinID {
			peer = nil
		}
		h.mu.Unlock()
		if peer != nil && m.Candidate != nil {
			if err := peer.HandleCandidate(*m.Candidate); err != nil {
				log.Printf("RTC %s: candidate: %v", s.nickname, err)
			}
		}

	case "desktop-invite":
		// данные для строки-приглашения десктопа: z228://host:port/?fp=…&k=…&n=…
		// Отпечаток ключа сертификата не секрет (его видит любой TLS-клиент), поэтому — любому вошедшему.
		h.mu.Lock()
		pin := h.certSPKI
		h.mu.Unlock()
		s.send("desktop-invite", map[string]any{"code": strings.TrimSpace(m.Text), "spki": pin, "name": h.opts.ServerName, "httpsPort": h.opts.HTTPSPort})

	case "admin-login":
		if h.guard.blocked(s.ip) {
			s.send("admin", map[string]any{"ok": false, "message": "Слишком много неверных попыток. Попробуйте через 15 минут."})
			return
		}
		if h.opts.AdminPassword == "" || subtle.ConstantTimeCompare([]byte(m.Password), []byte(h.opts.AdminPassword)) != 1 {
			if h.guard.fail(s.ip) {
				log.Printf("%s (%s): перебор пароля админа — IP заблокирован на 15 минут", s.nickname, s.ip)
			}
			time.Sleep(500 * time.Millisecond)
			s.send("admin", map[string]any{"ok": false, "message": "Неверный пароль."})
			return
		}
		h.mu.Lock()
		s.admin = true
		h.mu.Unlock()
		s.send("admin", map[string]any{"ok": true, "token": h.adminToken(s.clientID, s.nickname)})
		h.broadcastChannels()

	case "admin-logout":
		h.mu.Lock()
		s.admin = false
		h.mu.Unlock()
		s.send("admin", map[string]any{"ok": false})
		h.broadcastChannels()

	case "channel-create":
		if h.channelCreateRestricted.Load() && !h.canAny(s, PermCreateChannels, PermChannels) {
			s.sendError("Недостаточно прав для создания канала.")
			return
		}
		if !s.allow(4) {
			s.sendError("Подождите немного перед созданием следующего канала.")
			return
		}
		h.handleAdmin(s, m)
	case "folder-create":
		if !h.can(s, PermCreateFolders) {
			s.sendError("Недостаточно прав для создания папки.")
			return
		}
		if !s.allow(4) {
			s.sendError("Подождите немного перед созданием следующей папки.")
			return
		}
		h.handleFolders(s, m)
	case "folder-rename", "folder-access", "folder-delete", "channel-folder":
		if !h.can(s, PermAdmin) {
			s.sendError("Управлять папками может администратор.")
			return
		}
		h.handleFolders(s, m)
	case "channel-access", "channel-rename", "channel-delete", "channel-move", "kick", "disconnect-voice", "server-mute", "server-hum", "move-voice",
		"account-password-set", "channel-create-policy",
		"invites", "invite-create", "invite-delete", "invite-archive", "role-create", "role-delete", "role-move", "role-assign", "role-perms", "role-label-visibility", "backup-download",
		"ban", "unban", "bans", "member-delete", "ai-settings", "ai-config", "ai-vision", "ai-memory", "ai-memory-delete":
		if !h.can(s, cmdPerm[m.Type]) {
			s.sendError("Недостаточно прав.")
			return
		}
		switch m.Type {
		case "channel-create-policy":
			h.setChannelCreatePolicy(s, m.Value)
			return
		case "channel-access":
			h.setChannelAccess(s, m)
			return
		case "account-password-set":
			h.resetAccountPassword(s, m)
			return
		case "ban", "unban", "bans", "member-delete":
			h.handleBans(s, m)
			return
		case "ai-settings", "ai-config", "ai-vision", "ai-memory", "ai-memory-delete":
			h.handleAIConfig(s, m)
			return
		}
		if m.Type == "backup-download" {
			s.send("backup-link", map[string]any{"url": "/api/backup?t=" + h.backupToken()})
			return
		}
		if strings.HasPrefix(m.Type, "invite") {
			h.handleInvites(s, m)
			return
		}
		if strings.HasPrefix(m.Type, "role-") {
			h.handleRoles(s, m)
			return
		}
		h.handleAdmin(s, m)

	default:
		s.sendError("Неизвестная команда: " + m.Type)
	}
}

func (h *Hub) handleAdmin(s *session, m *inMsg) {
	ctx := context.Background()
	st := h.opts.Store
	switch m.Type {
	case "channel-create":
		name := channelName(m.Name, m.Kind)
		if name == "" || (m.Kind != "text" && m.Kind != "voice") {
			s.sendError("Укажите тип и название канала.")
			return
		}
		if m.FolderID != 0 {
			folder, err := st.Channel(ctx, m.FolderID)
			if err != nil || folder.Kind != "folder" || !h.canSee(ctx, s, folder) {
				s.sendError("Папка не найдена.")
				return
			}
		}
		ch, err := st.CreateChannelInFolder(ctx, m.Kind, name, m.FolderID)
		if err != nil {
			s.sendError("Не удалось создать канал.")
			return
		}
		h.broadcastChannels()
		s.send("channel-created", map[string]any{"id": ch.ID, "kind": ch.Kind})
		return
	case "channel-rename":
		ch, err := st.Channel(ctx, m.ID)
		if err != nil || (ch.Kind != "text" && ch.Kind != "voice") || !h.canSee(ctx, s, ch) {
			s.sendError("Канал не найден.")
			return
		}
		name := channelName(m.Name, ch.Kind)
		if name == "" {
			s.sendError("Пустое название.")
			return
		}
		if err := st.RenameChannel(ctx, m.ID, name); err != nil {
			s.sendError("Не удалось переименовать.")
			return
		}
	case "channel-move":
		ch, err := st.Channel(ctx, m.ID)
		if err != nil || (ch.Kind != "text" && ch.Kind != "voice") || !h.canSee(ctx, s, ch) {
			s.sendError("Канал не найден.")
			return
		}
		if err := st.MoveChannel(ctx, m.ID, m.Dir); err != nil {
			s.sendError("Не удалось переместить.")
			return
		}
	case "channel-delete":
		chs, _ := st.Channels(ctx)
		var target store.Channel
		same := 0
		for _, c := range chs {
			if c.ID == m.ID {
				target = c
			}
		}
		for _, c := range chs {
			if c.Kind == target.Kind {
				same++
			}
		}
		if target.ID == 0 || !h.canSee(ctx, s, target) {
			s.sendError("Канал не найден.")
			return
		}
		if same <= 1 {
			s.sendError("Нельзя удалить последний канал такого типа.")
			return
		}
		if err := st.DeleteChannel(ctx, m.ID); err != nil {
			s.sendError("Не удалось удалить.")
			return
		}
		if target.Kind == "voice" {
			for _, p := range h.peersInVoice(target.ID) {
				p.Close()
			}
		}
	case "kick":
		h.mu.Lock()
		target := h.sessions[m.SessionID]
		h.mu.Unlock()
		if target == nil {
			s.sendError("Пользователь не в сети.")
			return
		}
		target.send("kicked", map[string]any{"message": "Вас отключил администратор " + s.nickname + "."})
		go func() {
			time.Sleep(200 * time.Millisecond)
			h.dropSession(target)
			h.broadcastPresence()
		}()
		return
	case "move-voice":
		// перенести человека в другой голосовой канал: соединение переподключает сам клиент
		h.voiceMu.Lock()
		defer h.voiceMu.Unlock()
		ch, err := h.voiceChannelLocked(ctx, m.ID)
		if err != nil || !h.canSee(ctx, s, ch) {
			s.sendError("Голосовой канал не найден.")
			return
		}
		h.mu.Lock()
		target := h.sessions[m.SessionID]
		inVoice := target != nil && target.voiceChannel != 0
		h.mu.Unlock()
		if !inVoice {
			s.sendError("Человек не в голосовом канале.")
			return
		}
		if _, message := h.voiceCanEnterLocked(ctx, target, ch); message != "" {
			s.sendError(message)
			return
		}
		target.send("voice-move", map[string]any{"channelId": ch.ID, "by": s.nickname})
		return
	case "server-mute", "server-hum":
		h.mu.Lock()
		target := h.sessions[m.SessionID]
		if target != nil {
			mode := sfu.AudioMuted
			if m.Type == "server-hum" {
				mode = sfu.AudioHum
			}
			key := strings.ToLower(target.nickname)
			if m.Value {
				h.audioBy[key] = mode
			} else if h.audioBy[key] == mode {
				delete(h.audioBy, key)
			}
			for _, current := range h.sessionsForNickLocked(target.nickname) {
				current.audioMode = h.audioBy[key]
				if current.peer != nil {
					current.peer.SetAudioMode(current.audioMode)
				}
			}
		}
		h.mu.Unlock()
		if target == nil {
			s.sendError("Пользователь не в сети.")
			return
		}
		h.broadcastPresence()
		return
	case "disconnect-voice":
		h.mu.Lock()
		target := h.sessions[m.SessionID]
		h.mu.Unlock()
		if target != nil {
			h.voiceLeave(target, "")
		}
		return
	}
	h.broadcastChannels()
}

func (h *Hub) peersInVoice(channelID int64) []*sfu.Peer {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []*sfu.Peer
	for _, s := range h.sessions {
		if s.voiceChannel == channelID && s.peer != nil {
			out = append(out, s.peer)
		}
	}
	return out
}

// ---------- вспомогательное ----------

func clampText(t string) string {
	t = strings.TrimRightFunc(t, unicode.IsSpace)
	t = strings.TrimLeft(t, "\r\n")
	if r := []rune(t); len(r) > maxText {
		t = string(r[:maxText])
	}
	return t
}

func channelName(name, _ string) string {
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > 50 {
		name = string(r[:50])
	}
	return name
}

var uploadURL = regexp.MustCompile(`^/uploads/[a-f0-9]{24}(\.[a-z0-9]{1,8})?$`)

func (h *Hub) validAttachments(ctx context.Context, s *session, channelID int64, in []store.Attachment) []store.Attachment {
	out := []store.Attachment{}
	for _, a := range in {
		if len(out) >= 10 {
			break
		}
		if !uploadURL.MatchString(a.URL) {
			continue
		}
		fi, err := os.Stat(filepath.Join(h.opts.UploadDir, filepath.Base(a.URL)))
		if err != nil || fi.IsDir() || !h.canAttach(ctx, s, a.URL, channelID) {
			continue
		}
		name := filepath.Base(strings.ReplaceAll(a.Name, "\\", "/"))
		if r := []rune(name); len(r) > 120 {
			name = string(r[:120])
		}
		if name == "" || name == "." {
			name = filepath.Base(a.URL)
		}
		out = append(out, store.Attachment{
			URL:    a.URL,
			Name:   name,
			Mime:   mimeForExt(filepath.Ext(a.URL)),
			Size:   fi.Size(),
			Width:  clampInt(a.Width, 0, 20000),
			Height: clampInt(a.Height, 0, 20000),
		})
	}
	return out
}

func clampInt(v, lo, hi int) int {
	return max(lo, min(hi, v))
}

func storeErr(err error, def string) string {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "Сообщение не найдено."
	case errors.Is(err, store.ErrForbidden):
		return "Это не ваше сообщение."
	default:
		return def
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// SessionNick — ник по id сессии (для HTTP-загрузок).
func (h *Hub) SessionNick(id string) (string, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.sessions[id]
	if s == nil {
		return "", false
	}
	return s.nickname, true
}
