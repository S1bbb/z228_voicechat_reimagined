package app

import (
	"cmp"
	"context"
	"errors"
	"log"
	"slices"
	"strconv"
	"time"

	"zalupa228local/internal/sfu"
	"zalupa228local/internal/store"
)

type temporaryVoiceRoom struct {
	channel store.Channel
	ownerID string
}

type channelView struct {
	store.Channel
	TemporaryOwnerID string `json:"temporaryOwnerId,omitempty"`
	VoiceLockOwnerID string `json:"voiceLockOwnerId,omitempty"`
}

// channelState takes a consistent snapshot of persistent channels and live room metadata.
func (h *Hub) channelState(ctx context.Context) ([]store.Channel, map[int64]channelView, error) {
	h.voiceMu.Lock()
	defer h.voiceMu.Unlock()
	channels, err := h.opts.Store.Channels(ctx)
	if err != nil {
		return nil, nil, err
	}
	metadata := make(map[int64]channelView, len(h.temporaryVoice)+len(h.voiceLocks))
	for id, ownerID := range h.voiceLocks {
		metadata[id] = channelView{VoiceLockOwnerID: ownerID}
	}
	temporary := make([]store.Channel, 0, len(h.temporaryVoice))
	for id, room := range h.temporaryVoice {
		view := metadata[id]
		view.TemporaryOwnerID = room.ownerID
		metadata[id] = view
		temporary = append(temporary, room.channel)
	}
	slices.SortFunc(temporary, func(a, b store.Channel) int {
		return cmp.Compare(b.ID, a.ID)
	})
	return append(channels, temporary...), metadata, nil
}

func channelViews(channels []store.Channel, metadata map[int64]channelView) []channelView {
	views := make([]channelView, 0, len(channels))
	for _, channel := range channels {
		view := metadata[channel.ID]
		view.Channel = channel
		views = append(views, view)
	}
	return views
}

func (h *Hub) voiceChannelLocked(ctx context.Context, id int64) (store.Channel, error) {
	if id < 0 {
		if room, ok := h.temporaryVoice[id]; ok {
			return room.channel, nil
		}
		return store.Channel{}, store.ErrNotFound
	}
	channel, err := h.opts.Store.Channel(ctx, id)
	if err == nil && channel.Kind != "voice" {
		return store.Channel{}, store.ErrNotFound
	}
	return channel, err
}

func (h *Hub) voiceCanEnterLocked(ctx context.Context, s *session, channel store.Channel) (code, message string) {
	if !h.canSee(ctx, s, channel) {
		return "voice-not-found", "Голосовой канал не найден."
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.voiceChannel == channel.ID {
		return "", ""
	}
	if h.voiceLocks[channel.ID] != "" {
		return "voice-locked", "Вход в голосовой канал закрыт."
	}
	if channel.VoiceLimit > 0 {
		occupants := 0
		for _, user := range h.sessions {
			if user.voiceChannel == channel.ID {
				occupants++
			}
		}
		if occupants >= channel.VoiceLimit {
			return "voice-full", "В голосовом канале нет свободных мест."
		}
	}
	return "", ""
}

func (h *Hub) setVoiceLimit(s *session, m *inMsg) {
	if m.VoiceLimit == nil || *m.VoiceLimit < 0 {
		s.sendError("Укажите целое число участников. 0 — без ограничения.")
		return
	}
	ctx := context.Background()
	h.voiceMu.Lock()
	channel, err := h.voiceChannelLocked(ctx, m.ChannelID)
	switch {
	case err != nil || !h.canSee(ctx, s, channel):
		h.voiceMu.Unlock()
		s.sendError("Голосовой канал не найден.")
		return
	case channel.ID < 0:
		room := h.temporaryVoice[channel.ID]
		if room.ownerID != s.id {
			h.voiceMu.Unlock()
			s.sendError("Лимит этой комнаты меняет её создатель.")
			return
		}
		room.channel.VoiceLimit = *m.VoiceLimit
		h.temporaryVoice[channel.ID] = room
	default:
		if !h.can(s, PermChannels) {
			h.voiceMu.Unlock()
			s.sendError("Недостаточно прав.")
			return
		}
		err = h.opts.Store.SetVoiceLimit(ctx, channel.ID, *m.VoiceLimit)
	}
	h.voiceMu.Unlock()
	if err != nil {
		s.sendError("Не удалось сохранить лимит.")
		return
	}
	h.broadcastChannels()
}

func (h *Hub) setVoiceLock(s *session, m *inMsg) {
	h.voiceMu.Lock()
	h.mu.Lock()
	inRoom := m.ChannelID != 0 && s.voiceChannel == m.ChannelID && s.peer != nil
	h.mu.Unlock()
	if !inRoom {
		h.voiceMu.Unlock()
		s.sendError("Сначала войдите в голосовой канал.")
		return
	}
	owner := h.voiceLocks[m.ChannelID]
	if owner != "" && owner != s.id {
		h.voiceMu.Unlock()
		s.sendError("Вход может открыть участник, который его закрыл.")
		return
	}
	if m.Value {
		if h.voiceLocks == nil {
			h.voiceLocks = make(map[int64]string)
		}
		h.voiceLocks[m.ChannelID] = s.id
	} else {
		delete(h.voiceLocks, m.ChannelID)
	}
	h.voiceMu.Unlock()
	h.broadcastChannels()
}

func (h *Hub) voiceJoin(s *session, m *inMsg) {
	joinID := m.JoinID
	if len(joinID) > 64 {
		joinID = joinID[:64]
	}
	create := m.Type == "voice-temp-create"
	limit := 0
	if create && m.VoiceLimit != nil {
		limit = *m.VoiceLimit
	}
	ctx := context.Background()
	h.voiceMu.Lock()
	h.mu.Lock()
	registered := h.sessions[s.id] == s
	previous := s.voiceChannel
	h.mu.Unlock()
	if !registered {
		h.voiceMu.Unlock()
		return
	}

	var channel store.Channel
	var code, message string
	if create {
		switch {
		case limit < 0:
			code, message = "voice-invalid-limit", "Укажите целое число участников. 0 — без ограничения."
		case !s.allow(4):
			code, message = "voice-create-rate", "Подождите немного перед созданием следующей комнаты."
		default:
			name := channelName(m.Name, "voice")
			if name == "" {
				name = channelName("Комната "+s.nickname, "voice")
			}
			// SQLite channel IDs are positive. Negative runtime IDs also fit JS safe integers.
			if h.nextTemporaryVoiceID == 0 {
				h.nextTemporaryVoiceID = -time.Now().UnixMicro()
			}
			h.nextTemporaryVoiceID--
			channel = store.Channel{ID: h.nextTemporaryVoiceID, Kind: "voice", Name: name, VoiceLimit: limit}
		}
	} else {
		var err error
		channel, err = h.voiceChannelLocked(ctx, m.ChannelID)
		if err != nil {
			code, message = "voice-not-found", "Голосовой канал не найден."
		} else {
			code, message = h.voiceCanEnterLocked(ctx, s, channel)
		}
	}

	// The client closes its old peer when starting a switch, including one it cannot complete.
	channelsChanged := false
	if previous != 0 && (previous != channel.ID || code != "") {
		channelsChanged = h.leaveVoiceLocked(s)
	}
	signal := func(typ string, payload map[string]any) {
		payload["joinId"] = joinID
		s.send(typ, payload)
	}
	if code != "" {
		signal("voice-left", map[string]any{"code": code, "message": message})
		h.voiceMu.Unlock()
		if previous != 0 {
			h.publishVoiceChange(channelsChanged)
		}
		return
	}

	h.mu.Lock()
	old := s.peer
	s.peer = nil
	s.joinID = joinID
	h.mu.Unlock()
	if old != nil {
		old.Close()
	}
	var peer *sfu.Peer
	onClosed := func() {
		// Close can invoke the callback synchronously while a voice transition holds voiceMu.
		go func() {
			h.voiceMu.Lock()
			left, changed := h.finishVoiceLeaveLocked(s, peer, "")
			h.voiceMu.Unlock()
			if left {
				h.publishVoiceChange(changed)
			}
		}()
	}
	// Send the channel ID before the SFU sends its first offer. The channel list follows.
	signal("voice-joined", map[string]any{"channelId": channel.ID, "temporary": channel.ID < 0})
	var err error
	peer, err = h.opts.SFU.Join(strconv.FormatInt(channel.ID, 10), s.id, signal, onClosed)
	if err != nil {
		log.Printf("RTC join: %v", err)
		channelsChanged = h.leaveVoiceLocked(s) || channelsChanged
		signal("voice-left", map[string]any{"code": "voice-connect-failed", "message": "Не удалось подключиться к голосу."})
		h.voiceMu.Unlock()
		h.publishVoiceChange(channelsChanged)
		return
	}
	if create {
		if h.temporaryVoice == nil {
			h.temporaryVoice = make(map[int64]temporaryVoiceRoom)
		}
		h.temporaryVoice[channel.ID] = temporaryVoiceRoom{channel: channel, ownerID: s.id}
		channelsChanged = true
	}
	h.mu.Lock()
	peer.SetAudioMode(s.audioMode)
	peer.SetMicOff(s.muted || s.deafened)
	s.peer = peer
	s.voiceChannel = channel.ID
	s.qAt = time.Time{}
	s.screen = false
	s.camera = false
	h.mu.Unlock()
	h.trackVoice(s, channel.ID, channel.Name)
	h.voiceMu.Unlock()
	h.publishVoiceChange(channelsChanged)
}

func (h *Hub) voiceLeave(s *session, joinID string) {
	h.voiceMu.Lock()
	left, changed := h.finishVoiceLeaveLocked(s, nil, joinID)
	h.voiceMu.Unlock()
	if left {
		h.publishVoiceChange(changed)
	}
}

func (h *Hub) finishVoiceLeaveLocked(s *session, expected *sfu.Peer, joinID string) (left, channelsChanged bool) {
	h.mu.Lock()
	current := s.peer
	currentJoinID := s.joinID
	roomID := s.voiceChannel
	h.mu.Unlock()
	if roomID == 0 || (expected != nil && current != expected) || (joinID != "" && currentJoinID != joinID) {
		return false, false
	}
	ownerDeparted := h.temporaryVoice[roomID].ownerID == s.id
	channelsChanged = h.leaveVoiceLocked(s)
	reconnect := expected != nil && expected.Lost() && !ownerDeparted
	s.send("voice-left", map[string]any{"joinId": currentJoinID, "reconnect": reconnect})
	return true, channelsChanged
}

type voiceDeparture struct {
	user   *session
	peer   *sfu.Peer
	joinID string
}

func (s *session) detachVoiceLocked() voiceDeparture {
	departure := voiceDeparture{user: s, peer: s.peer, joinID: s.joinID}
	s.peer = nil
	s.voiceChannel = 0
	s.qAt = time.Time{}
	s.screen = false
	s.camera = false
	return departure
}

// leaveVoiceLocked releases the seat and any lock owned by this session. A temporary
// room disappears with its owner, so detach all its peers before closing any of them.
func (h *Hub) leaveVoiceLocked(s *session) bool {
	h.mu.Lock()
	roomID := s.voiceChannel
	if roomID == 0 {
		h.mu.Unlock()
		return false
	}
	departures := []voiceDeparture{s.detachVoiceLocked()}
	closesRoom := h.temporaryVoice[roomID].ownerID == s.id
	opensRoom := h.voiceLocks[roomID] == s.id
	if closesRoom {
		delete(h.temporaryVoice, roomID)
		for _, other := range h.sessions {
			if other.voiceChannel == roomID {
				departures = append(departures, other.detachVoiceLocked())
			}
		}
	}
	if opensRoom || closesRoom {
		delete(h.voiceLocks, roomID)
	}
	h.mu.Unlock()
	for _, departure := range departures {
		if departure.peer != nil {
			departure.peer.Close()
		}
		h.trackVoice(departure.user, 0, "")
		if departure.user != s {
			departure.user.send("voice-left", map[string]any{
				"joinId": departure.joinID, "code": "voice-room-closed", "message": "Временная комната закрыта.",
			})
		}
	}
	return opensRoom || closesRoom
}

func (h *Hub) publishVoiceChange(channelsChanged bool) {
	if channelsChanged {
		h.broadcastChannels()
	} else {
		h.broadcastPresence()
	}
}

func (h *Hub) disconnectUnavailableVoice(s *session) {
	h.voiceMu.Lock()
	h.mu.Lock()
	peer, roomID := s.peer, s.voiceChannel
	h.mu.Unlock()
	ctx := context.Background()
	channel, err := h.voiceChannelLocked(ctx, roomID)
	if peer != nil && (errors.Is(err, store.ErrNotFound) || (err == nil && !h.canSee(ctx, s, channel))) {
		peer.Close()
	}
	h.voiceMu.Unlock()
}
