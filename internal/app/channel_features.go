package app

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"zalupa228local/internal/store"
)

const uploadLimitKey = "upload_limit_mb"
const maxUploadMB = 1024

func (h *Hub) sessionList(except *session) []*session {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := make([]*session, 0, len(h.sessions))
	for _, s := range h.sessions {
		if s != except {
			list = append(list, s)
		}
	}
	return list
}

func (h *Hub) canSee(ctx context.Context, s *session, ch store.Channel) bool {
	h.mu.Lock()
	admin := s.admin
	h.mu.Unlock()
	return h.canSeeAs(ctx, s.nickname, admin, ch)
}

func (h *Hub) canSeeAs(ctx context.Context, nick string, admin bool, ch store.Channel) bool {
	switch ch.Kind {
	case "dm":
		members, err := h.opts.Store.DMMembers(ctx, ch.ID)
		return err == nil && slices.Contains(members, strings.ToLower(nick))
	case "text", "voice":
		if ch.Access == nil || admin || slices.Contains(ch.Access.Members, strings.ToLower(nick)) {
			return true
		}
		role, perms, err := h.opts.Store.ChannelRole(ctx, nick)
		return err == nil && (slices.Contains(perms, PermAdmin) || slices.Contains(ch.Access.Roles, role))
	default:
		return false
	}
}

func (h *Hub) visibleChannels(ctx context.Context, s *session, all []store.Channel) []store.Channel {
	visible := make([]store.Channel, 0, len(all))
	for _, ch := range all {
		if h.canSee(ctx, s, ch) {
			visible = append(visible, ch)
		}
	}
	return visible
}

func (h *Hub) visiblePresence(ctx context.Context, s *session, users []userView, channels []store.Channel) []userView {
	visible := make(map[int64]bool, len(channels))
	for _, ch := range channels {
		if ch.Kind == "voice" && h.canSee(ctx, s, ch) {
			visible[ch.ID] = true
		}
	}
	filtered := slices.Clone(users)
	for i, u := range filtered {
		if u.VoiceChannel != 0 && !visible[u.VoiceChannel] {
			filtered[i] = userView{ID: u.ID, Nickname: u.Nickname, Admin: u.Admin}
		}
	}
	return filtered
}

func (h *Hub) setChannelAccess(s *session, m *inMsg) {
	ctx := context.Background()
	ch, err := h.opts.Store.Channel(ctx, m.ID)
	if err != nil || (ch.Kind != "text" && ch.Kind != "voice") || !h.canSee(ctx, s, ch) {
		s.sendError("Канал не найден.")
		return
	}
	var rules *store.ChannelRules
	if m.Value {
		rules = &store.ChannelRules{}
		roles, _, err := h.opts.Store.Roles(ctx)
		if err != nil {
			s.sendError("Не удалось загрузить роли.")
			return
		}
		for _, role := range roles {
			if slices.Contains(m.RoleIDs, role.ID) {
				rules.Roles = append(rules.Roles, role.ID)
			}
		}
		if len(m.Keys) > 300 {
			s.sendError("В списке доступа может быть не больше 300 участников.")
			return
		}
		for _, raw := range m.Keys {
			nick, ok := normalizeNick(raw)
			if !ok {
				continue
			}
			if _, known, err := h.opts.Store.MemberNick(ctx, nick); err == nil && known {
				key := strings.ToLower(nick)
				if !slices.Contains(rules.Members, key) {
					rules.Members = append(rules.Members, key)
				}
			}
		}
	}
	if err := h.opts.Store.SetChannelRules(ctx, ch.ID, rules); err != nil {
		s.sendError("Не удалось изменить доступ.")
		return
	}
	h.broadcastChannels()
}

func (h *Hub) loadUploadLimit() {
	h.uploadLimit.Store(h.opts.MaxUploadBytes)
	if raw, ok, err := h.opts.Store.GetSetting(context.Background(), uploadLimitKey); err == nil && ok {
		if mb, err := strconv.Atoi(raw); err == nil && mb >= 1 && mb <= maxUploadMB {
			h.uploadLimit.Store(int64(mb) << 20)
		}
	}
}

func (h *Hub) setUploadLimit(s *session, mb int) {
	if mb < 1 || mb > maxUploadMB {
		s.sendError("Введите лимит от 1 до 1024 МБ.")
		return
	}
	h.featureMu.Lock()
	defer h.featureMu.Unlock()
	if err := h.opts.Store.SetSetting(context.Background(), uploadLimitKey, strconv.Itoa(mb)); err != nil {
		s.sendError("Не удалось сохранить лимит загрузки.")
		return
	}
	limit := int64(mb) << 20
	h.uploadLimit.Store(limit)
	h.broadcast("upload-limit", map[string]any{"maxUploadBytes": limit}, nil)
}

func (h *Hub) inviteToVoice(s *session, m *inMsg) {
	if !s.allow(3) {
		s.sendError("Слишком много приглашений, попробуйте чуть позже.")
		return
	}
	ctx := context.Background()
	nick, ok := normalizeNick(m.Name)
	if !ok || strings.EqualFold(nick, s.nickname) || strings.EqualFold(nick, botNick) {
		s.sendError("Этому участнику нельзя отправить приглашение.")
		return
	}
	peer, known, err := h.opts.Store.MemberNick(ctx, nick)
	if err != nil || !known {
		s.sendError("Участник не найден.")
		return
	}
	h.mu.Lock()
	room := s.voiceChannel
	target := h.byNick[strings.ToLower(peer)]
	admin := target != nil && target.admin
	h.mu.Unlock()
	ch, err := h.opts.Store.Channel(ctx, room)
	if err != nil || ch.Kind != "voice" || !h.canSee(ctx, s, ch) || !h.canSeeAs(ctx, peer, admin, ch) {
		s.sendError("Участнику нужен доступ к вашему голосовому каналу.")
		return
	}
	dm, err := h.opts.Store.OpenDM(ctx, s.nickname, peer)
	if err != nil {
		s.sendError("Не удалось открыть личные сообщения.")
		return
	}
	msg, err := h.opts.Store.CreateVoiceInvite(ctx, dm, room, s.nickname)
	if err != nil {
		s.sendError("Не удалось отправить приглашение.")
		return
	}
	h.sendDMs(strings.ToLower(s.nickname))
	h.sendDMs(strings.ToLower(peer))
	h.broadcastIn(dm, "message", map[string]any{"message": msg, "from": s.id}, nil)
	s.send("voice-invite-sent", map[string]any{"id": dm, "name": peer})
}
