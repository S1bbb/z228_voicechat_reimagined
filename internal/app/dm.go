package app

import (
	"context"
	"errors"
	"log"
	"strings"

	"zalupa228local/internal/store"
)

// Личные сообщения: канал kind="dm" на двоих. В общий список каналов не попадает, сообщения
// получают только его участники.

func (h *Hub) channelAccess(ctx context.Context, s *session, id int64) (store.Channel, bool) {
	ch, err := h.opts.Store.Channel(ctx, id)
	return ch, err == nil && (ch.Kind == "text" || ch.Kind == "dm") && h.canSee(ctx, s, ch)
}

func (h *Hub) broadcastIn(channelID int64, typ string, payload map[string]any, except *session) {
	ctx := context.Background()
	ch, err := h.opts.Store.Channel(ctx, channelID)
	if err != nil {
		return
	}
	if ch.Kind == "text" && ch.Access == nil && ch.FolderAccess == nil {
		h.broadcast(typ, payload, except)
		return
	}
	b := encode(typ, payload)
	if ch.Kind == "dm" {
		members, err := h.opts.Store.DMMembers(ctx, ch.ID)
		if err != nil {
			return
		}
		h.mu.Lock()
		list := make([]*session, 0, len(members))
		for _, n := range members {
			for _, t := range h.sessionsForNickLocked(n) {
				if t != except {
					list = append(list, t)
				}
			}
		}
		h.mu.Unlock()
		for _, t := range list {
			t.sendRaw(b)
		}
		return
	}
	for _, t := range h.sessionList(except) {
		if h.canSee(ctx, t, ch) {
			t.sendRaw(b)
		}
	}
}

// sendDMs отправляет человеку (если он в сети) список его личных каналов.
func (h *Hub) sendDMs(nickKey string) {
	h.mu.Lock()
	targets := h.sessionsForNickLocked(nickKey)
	h.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	list, err := h.opts.Store.DMsOf(context.Background(), nickKey)
	if err != nil {
		log.Printf("dms: %v", err)
		return
	}
	for _, target := range targets {
		target.send("dms", map[string]any{"dms": list})
	}
}

// openDM — команда dm-open {name}: найти или создать ЛС с человеком.
func (h *Hub) openDM(s *session, m *inMsg) {
	ctx := context.Background()
	peer, ok := normalizeNick(m.Name)
	if !ok || strings.EqualFold(peer, s.nickname) || strings.EqualFold(peer, botNick) {
		s.sendError("Написать этому человеку нельзя.")
		return
	}
	real, known, err := h.opts.Store.MemberNick(ctx, peer)
	if err != nil || !known {
		s.sendError("Такого человека нет на сервере.")
		return
	}
	id, err := h.opts.Store.OpenDM(ctx, s.nickname, real)
	if err != nil {
		log.Printf("dm-open: %v", err)
		s.sendError("Не удалось открыть личные сообщения.")
		return
	}
	h.sendDMs(strings.ToLower(s.nickname))
	h.sendDMs(strings.ToLower(real))
	s.send("dm-opened", map[string]any{"id": id})
}

func (h *Hub) inviteToVoice(s *session, m *inMsg) {
	if !s.allow(3) {
		s.sendError("Подождите немного перед отправкой следующего приглашения.")
		return
	}
	ctx := context.Background()
	peer, ok := normalizeNick(m.Name)
	if !ok || strings.EqualFold(peer, s.nickname) {
		s.sendError("Этому участнику нельзя отправить приглашение.")
		return
	}
	st := h.opts.Store
	peer, known, err := st.MemberNick(ctx, peer)
	if err != nil || !known {
		s.sendError("Участник не найден.")
		return
	}
	h.voiceMu.Lock()
	h.mu.Lock()
	roomID := s.voiceChannel
	h.mu.Unlock()
	room, roomErr := h.voiceChannelLocked(ctx, roomID)
	senderCanSee := roomErr == nil && h.canSee(ctx, s, room)
	h.voiceMu.Unlock()
	if !senderCanSee {
		s.sendError("Сначала подключитесь к голосовому каналу.")
		return
	}
	_, accountErr := st.Account(ctx, peer)
	if accountErr != nil && !errors.Is(accountErr, store.ErrNotFound) {
		s.sendError("Не удалось проверить доступ участника.")
		return
	}
	if !h.canSeeAs(ctx, peer, false, accountErr == nil, room) {
		s.sendError("Участнику нужен доступ к вашему голосовому каналу.")
		return
	}
	dm, err := st.OpenDM(ctx, s.nickname, peer)
	if err != nil {
		s.sendError("Не удалось открыть личные сообщения.")
		return
	}
	msg, err := st.CreateVoiceInvite(ctx, dm, room.ID, s.nickname)
	if err != nil {
		log.Printf("voice-invite: %v", err)
		s.sendError("Не удалось отправить приглашение.")
		return
	}
	h.sendDMs(strings.ToLower(s.nickname))
	h.sendDMs(strings.ToLower(peer))
	s.send("voice-invite-sent", map[string]any{"id": dm})
	h.broadcastIn(dm, "message", map[string]any{"message": msg, "from": s.id}, nil)
}
