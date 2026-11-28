package app

import (
	"context"
	"log"
	"slices"
	"strconv"
	"strings"

	"zalupa228local/internal/store"
)

const uploadLimitKey = "upload_limit_mb"
const maxUploadMB = 1024
const channelCreatePolicyKey = "channel_create_restricted"

func (h *Hub) loadChannelCreatePolicy() {
	value, _, err := h.opts.Store.GetSetting(context.Background(), channelCreatePolicyKey)
	if err != nil {
		log.Printf("channel creation policy: %v", err)
	}
	h.channelCreateRestricted.Store(err != nil || value == "true")
}

func (h *Hub) setChannelCreatePolicy(s *session, restricted bool) {
	h.featureMu.Lock()
	defer h.featureMu.Unlock()
	if err := h.opts.Store.SetSetting(context.Background(), channelCreatePolicyKey, strconv.FormatBool(restricted)); err != nil {
		s.sendError("Не удалось сохранить правило создания каналов.")
		return
	}
	h.channelCreateRestricted.Store(restricted)
	h.broadcast("channel-create-policy", map[string]any{"restricted": restricted}, nil)
}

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
	case "text", "voice", "folder":
		if admin || (ch.Access == nil && ch.FolderAccess == nil) {
			return true
		}
		role, perms, err := h.opts.Store.ChannelRole(ctx, nick)
		key := strings.ToLower(nick)
		allows := func(rules *store.ChannelRules) bool {
			return rules == nil || slices.Contains(rules.Members, key) || slices.Contains(rules.Roles, role)
		}
		return err == nil && (slices.Contains(perms, PermAdmin) || allows(ch.Access) && allows(ch.FolderAccess))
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
	folder := m.Type == "folder-access"
	if err != nil || (folder && ch.Kind != "folder") || (!folder && ch.Kind != "text" && ch.Kind != "voice") || !h.canSee(ctx, s, ch) {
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

func (h *Hub) handleFolders(s *session, m *inMsg) {
	ctx := context.Background()
	st := h.opts.Store
	if m.Type == "folder-access" {
		h.setChannelAccess(s, m)
		return
	}
	var err error
	switch m.Type {
	case "channel-folder":
		err = st.SetChannelFolder(ctx, m.ID, m.FolderID)
	case "folder-delete":
		err = st.DeleteEmptyFolder(ctx, m.ID)
		if err != nil {
			s.sendError("Удалить можно только пустую папку.")
			return
		}
	case "folder-create", "folder-rename":
		name := channelName(m.Name, "folder")
		if name == "" {
			s.sendError("Укажите название папки.")
			return
		}
		if m.Type == "folder-create" {
			_, err = st.CreateChannel(ctx, "folder", name)
		} else {
			ch, lookup := st.Channel(ctx, m.ID)
			if lookup != nil || ch.Kind != "folder" {
				s.sendError("Папка не найдена.")
				return
			}
			err = st.RenameChannel(ctx, m.ID, name)
		}
	}
	if err != nil {
		s.sendError("Не удалось сохранить изменения папки.")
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

// Conditions filter folder badges independently of the folder's access rules.
func (h *Hub) addLabelVisibility(s *session, payload map[string]any, roles []store.Role, assignments map[string]int64, visible []store.Channel) {
	verified := s.accountToken != ""
	myRole := assignments[strings.ToLower(s.nickname)]
	visibleIDs := make(map[int64]bool, len(visible))
	for _, channel := range visible {
		visibleIDs[channel.ID] = true
	}
	labels := []int64{}
	for _, role := range roles {
		rule := role.LabelVisibility
		if rule == nil || (verified && myRole == rule.RoleID && slices.ContainsFunc(rule.ChannelIDs, func(id int64) bool { return visibleIDs[id] })) {
			labels = append(labels, role.ID)
		}
	}
	payload["labelRoleIds"] = labels
	if h.can(s, PermAdmin) {
		rules := map[int64]*store.LabelVisibility{}
		for _, role := range roles {
			if role.LabelVisibility != nil {
				rules[role.ID] = role.LabelVisibility
			}
		}
		payload["labelRules"] = rules
	}
}

func (h *Hub) setLabelVisibility(s *session, m *inMsg) {
	ctx := context.Background()
	var rule *store.LabelVisibility
	if m.Value {
		roles, _, rolesErr := h.opts.Store.Roles(ctx)
		channels, channelsErr := h.opts.Store.Channels(ctx)
		if rolesErr != nil || channelsErr != nil {
			s.sendError("Не удалось загрузить роли и каналы.")
			return
		}
		if !slices.ContainsFunc(roles, func(role store.Role) bool { return role.ID == m.RequiredRoleID }) {
			s.sendError("Выберите роль для показа метки.")
			return
		}
		rule = &store.LabelVisibility{RoleID: m.RequiredRoleID}
		for _, channel := range channels {
			if slices.Contains(m.ChannelIDs, channel.ID) {
				rule.ChannelIDs = append(rule.ChannelIDs, channel.ID)
			}
		}
		if len(rule.ChannelIDs) == 0 {
			s.sendError("Выберите хотя бы один канал.")
			return
		}
	}
	if err := h.opts.Store.SetLabelVisibility(ctx, m.ID, rule); err != nil {
		s.sendError("Не удалось сохранить видимость метки.")
		return
	}
	h.broadcastChannels()
	s.send("label-visibility-saved", nil)
}
