package app

import (
	"context"
	"log"
	"slices"
	"strings"
)

// Права ролей. Админ по паролю может всё; роль с правом "admin" — тоже.
const (
	PermAdmin           = "admin"    // всё: роли, ИИ, резервные копии и права ниже
	PermAI              = "ai"       // звать ИИ (@ai, /ai)
	PermMessages        = "messages" // удалять чужие сообщения
	PermMute            = "mute"     // мьют для всех, отключить от голоса, перетаскивать между каналами
	PermKick            = "kick"     // выгонять и банить
	PermChannels        = "channels" // создавать, переименовывать, удалять каналы
	PermUnlimitedUpload = "unlimited_upload"
	PermInvites         = "invites" // ключи доступа
	PermCreateChannels  = "create_channels"
	PermCreateFolders   = "create_folders"
	PermCreateLabels    = "create_labels" // создание ролей-меток без прав
)

var allPerms = []string{PermAdmin, PermAI, PermMessages, PermMute, PermKick, PermChannels, PermInvites, PermUnlimitedUpload, PermCreateChannels, PermCreateFolders, PermCreateLabels}

// cmdPerm — какое право нужно для команды управления.
var cmdPerm = map[string]string{
	"channel-access":        PermChannels,
	"channel-rename":        PermChannels,
	"channel-delete":        PermChannels,
	"channel-move":          PermChannels,
	"kick":                  PermKick,
	"ban":                   PermKick,
	"member-delete":         PermAdmin,
	"invite-archive":        PermInvites,
	"unban":                 PermKick,
	"bans":                  PermKick,
	"disconnect-voice":      PermMute,
	"server-mute":           PermMute,
	"server-hum":            PermMute,
	"move-voice":            PermMute,
	"invites":               PermInvites,
	"invite-create":         PermInvites,
	"invite-delete":         PermInvites,
	"role-create":           PermCreateLabels,
	"channel-create-policy": PermAdmin,
	"role-delete":           PermAdmin,
	"role-move":             PermAdmin,
	"role-assign":           PermAdmin,
	"role-label-visibility": PermAdmin,
	"role-perms":            PermAdmin,
	"backup-download":       PermAdmin,
	"ai-settings":           PermAdmin,
	"ai-config":             PermAdmin,
	"ai-vision":             PermAdmin,
	"ai-memory":             PermAdmin,
	"ai-memory-delete":      PermAdmin,
	"account-password-set":  PermAdmin,
}

func validPerms(in []string) []string {
	out := []string{}
	for _, p := range allPerms {
		for _, q := range in {
			if q == p {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// can — есть ли у сессии право (админ по паролю или роль с этим правом / правом admin).
func (h *Hub) can(s *session, perm string) bool {
	return h.canAny(s, perm)
}

func (h *Hub) canAny(s *session, allowed ...string) bool {
	h.mu.Lock()
	admin, verified, nick := s.admin, s.accountVerified, s.nickname
	h.mu.Unlock()
	if admin {
		return true
	}
	if !verified {
		return false
	}
	perms, err := h.opts.Store.PermsOf(context.Background(), nick)
	if err != nil {
		log.Printf("perms: %v", err)
		return false
	}
	for _, p := range perms {
		if p == PermAdmin || slices.Contains(allowed, p) {
			return true
		}
	}
	return false
}

// ---------- баны ----------

func (h *Hub) sendBans(s *session) {
	list, err := h.opts.Store.Bans(context.Background())
	if err != nil {
		s.sendError("Не удалось загрузить баны.")
		return
	}
	s.send("bans", map[string]any{"bans": list})
}

// handleBans: ban {sessionId | name}, unban {id}, bans.
// Бан отключает все сессии выбранного человека. Отзыв приглашения закрывает вход для новых людей.
func (h *Hub) handleBans(s *session, m *inMsg) {
	ctx := context.Background()
	st := h.opts.Store
	switch m.Type {
	case "ban", "member-delete":
		h.accountMu.Lock()
		defer h.accountMu.Unlock()
		var target *session
		nick := ""
		h.mu.Lock()
		if m.SessionID != "" {
			target = h.sessions[m.SessionID]
		} else if n, ok := normalizeNick(m.Name); ok {
			nick = n
			for _, current := range h.sessionsForNickLocked(n) {
				target = current
				break
			}
		}
		var clientID, code string
		if target != nil {
			nick, clientID, code = target.nickname, target.clientID, target.inviteCode
		}
		targets := h.sessionsForNickLocked(nick)
		targetAdmin := slices.ContainsFunc(targets, func(current *session) bool { return current.admin })
		myAdmin := s.admin
		h.mu.Unlock()
		if nick == "" {
			s.sendError("Пользователь не найден.")
			return
		}
		if strings.EqualFold(nick, s.nickname) || targetAdmin && (!myAdmin || m.Type == "member-delete") {
			s.sendError("Действие недоступно для этого аккаунта.")
			return
		}
		real, known, err := st.MemberNick(ctx, nick)
		if err != nil || !known {
			s.sendError("Участник не найден.")
			return
		}
		nick = real
		reason, message := "banned", "Вас забанил администратор "+s.nickname+"."
		deleting := m.Type == "member-delete"
		if deleting {
			if !h.can(s, PermAdmin) || m.Text != nick {
				s.sendError("Для удаления введите ник участника.")
				return
			}
			if err := st.DeleteMember(ctx, nick); err != nil {
				s.sendError("Не удалось удалить аккаунт.")
				return
			}
			reason, message = "account", "Администратор удалил ваш аккаунт."
		} else if err := st.AddBan(ctx, nick, clientID, s.nickname, code); err != nil {
			s.sendError("Не удалось забанить.")
			return
		}
		log.Printf("%s: %s %s", s.nickname, m.Type, nick)
		for _, target := range targets {
			target.send("kicked", map[string]any{"message": message, "reason": reason})
			h.dropSession(target)
		}
		h.broadcastPresence()
		h.broadcast("member-gone", map[string]any{"nickname": nick, "deleted": deleting}, nil)
		if !deleting && h.can(s, PermInvites) {
			h.sendInvites(s)
		}
	case "unban":
		h.accountMu.Lock()
		defer h.accountMu.Unlock()
		member, err := st.RemoveBan(ctx, m.ID)
		if err != nil {
			s.sendError("Не удалось разбанить.")
			return
		}
		if member.Nickname != "" {
			h.broadcast("member", map[string]any{"member": member}, nil)
		}
	}
	h.sendBans(s)
}
