package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zalupa228local/internal/store"
	"zalupa228local/web"
)

func (g *mattermost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Version-Id", mmVersion+".z228")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	g.router.ServeHTTP(w, r)
}

func (g *mattermost) routes() {
	mux := http.NewServeMux()
	g.router = mux
	mux.HandleFunc("GET /api/v4/system/ping", func(w http.ResponseWriter, r *http.Request) {
		mmJSON(w, 200, mmObject{"status": "OK", "version": mmVersion})
	})
	mux.HandleFunc("GET /api/v4/config/client", g.config)
	mux.HandleFunc("GET /api/v4/license/client", func(w http.ResponseWriter, r *http.Request) {
		mmJSON(w, 200, map[string]string{"IsLicensed": "false", "Cloud": "false"})
	})
	mux.HandleFunc("POST /api/v4/users/login", g.login)
	mux.HandleFunc("POST /api/v4/users/login/type", func(w http.ResponseWriter, r *http.Request) {
		mmJSON(w, 200, mmObject{"auth_service": "", "is_deactivated": false})
	})
	mux.HandleFunc("POST /api/v4/users/mfa", func(w http.ResponseWriter, r *http.Request) {
		mmJSON(w, 200, mmObject{"mfa_required": false})
	})
	// В отличие от обычного WS, мобильный может авторизоваться первым кадром.
	mux.HandleFunc("GET /api/v4/websocket", g.websocket)
	add := func(pattern string, fn func(http.ResponseWriter, *http.Request, *mmSession)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			ms := g.authenticate(r)
			if ms == nil {
				mmError(w, 401, "Войдите в z228.")
				return
			}
			fn(w, r, ms)
		})
	}
	ok := func(w http.ResponseWriter, r *http.Request, ms *mmSession) { mmJSON(w, 200, mmObject{"status": "OK"}) }
	empty := func(w http.ResponseWriter, r *http.Request, ms *mmSession) { mmJSON(w, 200, []any{}) }
	add("POST /api/v4/users/logout", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		ms.s.stop()
		mmJSON(w, 200, mmObject{"status": "OK"})
	})
	add("GET /api/v4/users/me", func(w http.ResponseWriter, r *http.Request, ms *mmSession) { mmJSON(w, 200, g.user(ms.s.nickname)) })
	add("GET /api/v4/users/me/teams", func(w http.ResponseWriter, r *http.Request, ms *mmSession) { mmJSON(w, 200, []mmObject{g.team()}) })
	add("GET /api/v4/users/me/teams/members", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		mmJSON(w, 200, []mmObject{mmTeamMember(mmUserID(ms.s.nickname))})
	})
	add("GET /api/v4/teams/{team}", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		if !mmValidTeam(w, r) {
			return
		}
		mmJSON(w, 200, g.team())
	})
	add("GET /api/v4/teams/{team}/members/{user}", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		if !mmValidTeam(w, r) {
			return
		}
		mmJSON(w, 200, mmTeamMember(mmUserID(ms.s.nickname)))
	})
	add("GET /api/v4/users/me/teams/{team}/channels", g.channels)
	add("GET /api/v4/users/me/channels", g.channels)
	add("GET /api/v4/teams/{team}/channels", g.channels)
	add("GET /api/v4/users/me/teams/{team}/channels/members", g.channelMembers)
	add("GET /api/v4/users/me/channel_members", g.channelMembers)
	add("GET /api/v4/users/{user}/teams/{team}/channels/categories", g.categories)
	add("GET /api/v4/users/{user}/preferences", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		if !ms.ownUser(w, r) {
			return
		}
		ms.mu.Lock()
		prefs := append([]mmObject{}, ms.preferences...)
		ms.mu.Unlock()
		mmJSON(w, 200, prefs)
	})
	add("PUT /api/v4/users/{user}/preferences", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		if !ms.ownUser(w, r) {
			return
		}
		var prefs []mmObject
		if !mmDecode(w, r, &prefs) {
			return
		}
		ms.mu.Lock()
		for _, p := range prefs {
			p["user_id"] = mmUserID(ms.s.nickname)
			found := false
			for i, old := range ms.preferences {
				if old["category"] == p["category"] && old["name"] == p["name"] {
					ms.preferences[i] = p
					found = true
					break
				}
			}
			if !found {
				ms.preferences = append(ms.preferences, p)
			}
		}
		ms.mu.Unlock()
		ok(w, r, ms)
	})
	add("GET /api/v4/users/{user}/teams/unread", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		if !ms.ownUser(w, r) {
			return
		}
		mmJSON(w, 200, []mmObject{{"team_id": mmTeam, "msg_count": 0, "mention_count": 0}})
	})
	add("GET /api/v4/users", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		mmJSON(w, 200, mmPage(g.users(r.Context()), r))
	})
	add("POST /api/v4/users/ids", g.usersByIDs)
	add("POST /api/v4/users/usernames", g.usersByNames)
	add("POST /api/v4/users/status/ids", g.statuses)
	add("POST /api/v4/users/search", g.searchUsers)
	add("GET /api/v4/users/{user}", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		nick := g.findUser(r.Context(), r.PathValue("user"))
		if nick == "" {
			mmError(w, 404, "Пользователь не найден.")
			return
		}
		mmJSON(w, 200, g.user(nick))
	})
	add("GET /api/v4/users/{user}/image", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		if g.findUser(r.Context(), r.PathValue("user")) == "" {
			mmError(w, 404, "Пользователь не найден.")
			return
		}
		data, err := web.Static.ReadFile("static/icon-192.png")
		if err != nil {
			mmError(w, 500, "Аватар недоступен.")
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(data)
	})
	add("GET /api/v4/users/{user}/status", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		mmJSON(w, 200, g.status(r.PathValue("user")))
	})
	add("PUT /api/v4/users/{user}/status", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		if !ms.ownUser(w, r) {
			return
		}
		mmJSON(w, 200, g.status(mmUserID(ms.s.nickname)))
	})
	add("PUT /api/v4/users/{user}/sessions/device", ok)
	add("POST /api/v4/roles/names", g.roles)
	add("GET /api/v4/channels/{channel}", g.getChannel)
	add("GET /api/v4/channels/{channel}/members/{user}", g.getChannelMember)
	add("GET /api/v4/channels/{channel}/members", g.getChannelMemberList)
	add("POST /api/v4/channels/{channel}/members/ids", g.getChannelMemberList)
	add("GET /api/v4/channels/{channel}/stats", g.channelStats)
	add("POST /api/v4/channels/members/me/view", g.viewChannel)
	add("GET /api/v4/channels/{channel}/posts", g.history)
	add("GET /api/v4/channels/{channel}/pinned", g.pinned)
	add("POST /api/v4/posts", g.createPost)
	add("GET /api/v4/posts/{post}", g.getPost)
	add("GET /api/v4/posts/{post}/thread", g.thread)
	add("PUT /api/v4/posts/{post}/patch", g.editPost)
	add("PUT /api/v4/posts/{post}", g.editPost)
	add("DELETE /api/v4/posts/{post}", g.deletePost)
	add("GET /api/v4/posts/{post}/files/info", empty)
	add("GET /api/v4/commands", empty)
	add("GET /api/v4/emoji", empty)
	add("GET /api/v4/timezones", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		mmJSON(w, 200, []string{"Europe/Moscow", "UTC"})
	})
	add("GET /api/v4/plugins/webapp", empty)
	add("GET /api/v4/users/{user}/custom_profile_attributes", func(w http.ResponseWriter, r *http.Request, ms *mmSession) { mmJSON(w, 200, mmObject{}) })
	add("GET /api/v4/custom_profile_attributes/fields", empty)
	add("GET /api/v4/teams/{team}/threads/{user}", func(w http.ResponseWriter, r *http.Request, ms *mmSession) {
		mmJSON(w, 200, mmObject{"threads": []any{}, "total": 0, "total_unread_threads": 0, "total_unread_mentions": 0})
	})
	add("GET /plugins/com.mattermost.calls/{path...}", g.callsREST)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mmError(w, 501, "Этот метод Mattermost пока не поддерживается z228.")
	})
}

func (g *mattermost) config(w http.ResponseWriter, r *http.Request) {
	mmJSON(w, 200, map[string]string{
		"Version": mmVersion, "BuildNumber": "z228", "BuildHash": "z228-mattermost", "SiteName": g.h.opts.ServerName,
		"EnableSignInWithUsername": "true", "EnableSignInWithEmail": "false", "EnableUserCreation": "false", "EnableOpenServer": "false",
		"EnableEmailSignUp": "false", "EnableSignUpWithEmail": "false", "EnableLdap": "false", "EnableSaml": "false", "EnableMultifactorAuthentication": "false",
		"EnableUserAccessTokens": "false", "EnablePushNotifications": "false", "PushNotificationServer": "", "EnableFileAttachments": "false",
		"EnableCustomEmoji": "false", "EnableLinkPreviews": "false", "EnableCommands": "false", "EnableUserTypingMessages": "true",
		"EnablePostUsernameOverride": "false", "EnablePostIconOverride": "false", "EnablePublicLink": "false",
		"EnableReliableWebSockets": "false", "CollapsedThreads": "disabled", "EnableCustomUserStatuses": "false",
		"ExperimentalEnableAuthenticationTransfer": "false", "AllowEditPost": "always", "PostEditTimeLimit": "-1",
		"MaxPostSize": "4000", "MaxFileSize": "0", "EnableTutorial": "false", "EnableOnboardingFlow": "false",
		"ExperimentalDefaultChannels": "", "EnableClientPerformanceDebugging": "false", "EnableClientMetrics": "false",
		"EnableUserDeactivation": "false", "EnableDesktopNotifications": "false", "EnableAPIUserDeletion": "false",
		"EnableIncomingWebhooks": "false", "EnableOutgoingWebhooks": "false", "EnableOAuthServiceProvider": "false",
	})
}

func mmValidTeam(w http.ResponseWriter, r *http.Request) bool {
	if id := r.PathValue("team"); id != "" && id != mmTeam {
		mmError(w, 404, "Команда не найдена.")
		return false
	}
	return true
}
func (ms *mmSession) ownUser(w http.ResponseWriter, r *http.Request) bool {
	id := r.PathValue("user")
	if id != "me" && id != mmUserID(ms.s.nickname) {
		mmError(w, 403, "Нет доступа.")
		return false
	}
	return true
}
func mmPage(v []mmObject, r *http.Request) []mmObject {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 0 {
		page = 0
	}
	per := mmPerPage(r, 60)
	if page > len(v)/per {
		return []mmObject{}
	}
	start := page * per
	end := start + per
	if end > len(v) {
		end = len(v)
	}
	return v[start:end]
}
func mmPerPage(r *http.Request, def int) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if n < 1 {
		return def
	}
	if n > 200 {
		return 200
	}
	return n
}
func (g *mattermost) visibleChannels(ctx context.Context, ms *mmSession) ([]store.Channel, error) {
	chs, err := g.h.opts.Store.Channels(ctx)
	if err != nil {
		return nil, err
	}
	// ЛС не экспортируем: мобильная модель threads отличается от ответов z228.
	return chs, nil
}
func (g *mattermost) channels(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	if !mmValidTeam(w, r) {
		return
	}
	chs, err := g.visibleChannels(r.Context(), ms)
	if err != nil {
		mmError(w, 500, "Не удалось прочитать каналы.")
		return
	}
	out := []mmObject{}
	for _, ch := range chs {
		out = append(out, g.channel(ch))
	}
	mmJSON(w, 200, out)
}
func (g *mattermost) channelMembers(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	if !mmValidTeam(w, r) {
		return
	}
	chs, err := g.visibleChannels(r.Context(), ms)
	if err != nil {
		mmError(w, 500, "Не удалось прочитать каналы.")
		return
	}
	out := []mmObject{}
	for _, ch := range chs {
		out = append(out, ms.channelMember(ch.ID))
	}
	mmJSON(w, 200, out)
}
func (g *mattermost) categories(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	if !mmValidTeam(w, r) || !ms.ownUser(w, r) {
		return
	}
	chs, err := g.visibleChannels(r.Context(), ms)
	if err != nil {
		mmError(w, 500, "Не удалось прочитать каналы.")
		return
	}
	text, voice := []string{}, []string{}
	for _, ch := range chs {
		if ch.Kind == "voice" {
			voice = append(voice, mmID('c', ch.ID))
		} else {
			text = append(text, mmID('c', ch.ID))
		}
	}
	cats := []mmObject{}
	order := []string{}
	for i, c := range []struct {
		name, kind string
		ids        []string
	}{{"Каналы", "channels", text}, {"Голосовые каналы", "custom", voice}, {"Избранное", "favorites", []string{}}, {"Личные сообщения", "direct_messages", []string{}}} {
		id := mmID('k', int64(i+1))
		order = append(order, id)
		cats = append(cats, mmObject{"id": id, "user_id": mmUserID(ms.s.nickname), "team_id": mmTeam, "display_name": c.name, "type": c.kind, "sorting": "manual", "muted": false, "collapsed": false, "channel_ids": c.ids, "sort_order": i})
	}
	mmJSON(w, 200, mmObject{"categories": cats, "order": order})
}

func (g *mattermost) findUser(ctx context.Context, id string) string {
	g.mu.Lock()
	nick := g.names[id]
	g.mu.Unlock()
	if nick != "" {
		return nick
	}
	g.users(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.names[id]
}
func (g *mattermost) usersByIDs(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	var ids []string
	if !mmDecode(w, r, &ids) {
		return
	}
	out := []mmObject{}
	for _, id := range ids {
		if n := g.findUser(r.Context(), id); n != "" {
			out = append(out, g.user(n))
		}
	}
	mmJSON(w, 200, out)
}
func (g *mattermost) usersByNames(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	var names []string
	if !mmDecode(w, r, &names) {
		return
	}
	out := []mmObject{}
	for _, n := range names {
		if nick, ok, _ := g.h.opts.Store.MemberNick(r.Context(), n); ok {
			out = append(out, g.user(nick))
		}
	}
	mmJSON(w, 200, out)
}
func (g *mattermost) searchUsers(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	var req struct {
		Term string `json:"term"`
	}
	if !mmDecode(w, r, &req) {
		return
	}
	out := []mmObject{}
	for _, u := range g.users(r.Context()) {
		if strings.Contains(strings.ToLower(mmString(u, "username")), strings.ToLower(req.Term)) {
			out = append(out, u)
		}
	}
	mmJSON(w, 200, out)
}
func (g *mattermost) status(id string) mmObject {
	status := "offline"
	g.h.mu.Lock()
	for _, s := range g.h.sessions {
		if mmUserID(s.nickname) == id {
			status = "online"
			break
		}
	}
	g.h.mu.Unlock()
	return mmObject{"user_id": id, "status": status, "manual": false, "last_activity_at": time.Now().UnixMilli(), "active_channel": ""}
}
func (g *mattermost) statuses(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	var ids []string
	if !mmDecode(w, r, &ids) {
		return
	}
	out := []mmObject{}
	for _, id := range ids {
		out = append(out, g.status(id))
	}
	mmJSON(w, 200, out)
}

func (g *mattermost) roles(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	var names []string
	if !mmDecode(w, r, &names) {
		return
	}
	out := []mmObject{}
	for _, name := range names {
		perms := []string{}
		switch name {
		case "system_user":
			perms = []string{"view_members", "list_users_without_team", "read_public_channel", "create_post", "edit_post", "delete_post", "create_reactions", "remove_reactions", "use_channel_mentions", "use_group_mentions"}
		case "team_user":
			perms = []string{"view_team", "list_team_channels", "read_public_channel"}
		case "channel_user":
			perms = []string{"read_channel", "create_post", "edit_post", "delete_post", "create_reactions", "remove_reactions", "use_channel_mentions"}
		default:
			continue
		}
		out = append(out, mmObject{"id": mmUserID("role:" + name), "name": name, "display_name": name, "permissions": perms, "scheme_managed": true, "built_in": true, "create_at": 1, "update_at": 1, "delete_at": 0})
	}
	mmJSON(w, 200, out)
}

func (g *mattermost) publicChannel(w http.ResponseWriter, r *http.Request) (store.Channel, bool) {
	id := mmNumber(r.PathValue("channel"), 'c')
	ch, err := g.h.opts.Store.Channel(r.Context(), id)
	if err != nil || (ch.Kind != "text" && ch.Kind != "voice") {
		mmError(w, 404, "Канал не найден.")
		return ch, false
	}
	return ch, true
}
func (g *mattermost) getChannel(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	ch, ok := g.publicChannel(w, r)
	if ok {
		mmJSON(w, 200, g.channel(ch))
	}
}
func (g *mattermost) getChannelMember(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	ch, ok := g.publicChannel(w, r)
	if ok && ms.ownUser(w, r) {
		mmJSON(w, 200, ms.channelMember(ch.ID))
	}
}
func (g *mattermost) getChannelMemberList(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	ch, ok := g.publicChannel(w, r)
	if !ok {
		return
	}
	out := []mmObject{}
	for _, u := range mmPage(g.users(r.Context()), r) {
		m := ms.channelMember(ch.ID)
		m["user_id"] = u["id"]
		out = append(out, m)
	}
	mmJSON(w, 200, out)
}
func (g *mattermost) channelStats(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	ch, ok := g.publicChannel(w, r)
	if ok {
		mmJSON(w, 200, mmObject{"channel_id": mmID('c', ch.ID), "member_count": len(g.users(r.Context())), "guest_count": 0, "pinnedpost_count": 0})
	}
}
func (g *mattermost) viewChannel(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	var req struct {
		Channel string `json:"channel_id"`
	}
	if !mmDecode(w, r, &req) {
		return
	}
	id := mmNumber(req.Channel, 'c')
	ch, err := g.h.opts.Store.Channel(r.Context(), id)
	if err != nil || (ch.Kind != "text" && ch.Kind != "voice") {
		mmError(w, 404, "Канал не найден.")
		return
	}
	now := time.Now().UnixMilli()
	ms.mu.Lock()
	ms.lastViewed[id] = now
	ms.mu.Unlock()
	mmJSON(w, 200, mmObject{"status": "OK", "last_viewed_at_times": map[string]int64{req.Channel: now}})
}

func (g *mattermost) history(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	ch, ok := g.publicChannel(w, r)
	if !ok {
		return
	}
	if ch.Kind == "voice" {
		mmJSON(w, 200, mmPostList(nil, false, g))
		return
	}
	per := mmPerPage(r, 60)
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 0 || page > 10000 {
		mmError(w, 400, "Некорректная страница.")
		return
	}
	before := mmNumber(r.URL.Query().Get("before"), 'p')
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	after := mmNumber(r.URL.Query().Get("after"), 'p')
	messages, more, err := g.h.opts.Store.MattermostHistory(r.Context(), ch.ID, before, after, since, page*per, per)
	if err != nil {
		mmError(w, 500, "Не удалось загрузить историю.")
		return
	}
	mmJSON(w, 200, mmPostList(messages, more, g))
}
func mmPostList(messages []store.Message, more bool, g *mattermost) mmObject {
	order := []string{}
	posts := mmObject{}
	for i := len(messages) - 1; i >= 0; i-- {
		p := g.post(messages[i])
		id := mmString(p, "id")
		order = append(order, id)
		posts[id] = p
	}
	next := ""
	if more && len(messages) > 0 {
		next = mmID('p', messages[0].ID)
	}
	return mmObject{"order": order, "posts": posts, "next_post_id": next, "prev_post_id": "", "has_next": more, "first_inaccessible_post_time": 0}
}
func (g *mattermost) readablePost(w http.ResponseWriter, r *http.Request, ms *mmSession) (store.Message, bool) {
	m, err := g.h.opts.Store.Message(r.Context(), mmNumber(r.PathValue("post"), 'p'))
	if err != nil {
		mmError(w, 404, "Сообщение не найдено.")
		return m, false
	}
	ch, _, ok := g.h.channelAccess(r.Context(), ms.s, m.ChannelID)
	if !ok || ch.Kind != "text" {
		mmError(w, 404, "Сообщение не найдено.")
		return m, false
	}
	return m, true
}
func (g *mattermost) getPost(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	m, ok := g.readablePost(w, r, ms)
	if ok {
		mmJSON(w, 200, g.post(m))
	}
}
func (g *mattermost) pinned(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	if _, ok := g.publicChannel(w, r); ok {
		mmJSON(w, 200, mmPostList(nil, false, g))
	}
}
func (g *mattermost) thread(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	m, ok := g.readablePost(w, r, ms)
	if ok {
		messages, more, err := g.h.opts.Store.MattermostThread(r.Context(), m.ChannelID, m.ID)
		if err != nil {
			mmError(w, 500, "Не удалось загрузить ответы.")
			return
		}
		mmJSON(w, 200, mmPostList(messages, more, g))
	}
}

func (g *mattermost) createPost(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	var req struct {
		Channel string   `json:"channel_id"`
		Message string   `json:"message"`
		Root    string   `json:"root_id"`
		Pending string   `json:"pending_post_id"`
		Files   []string `json:"file_ids"`
	}
	if !mmDecode(w, r, &req) {
		return
	}
	id := mmNumber(req.Channel, 'c')
	ch, err := g.h.opts.Store.Channel(r.Context(), id)
	if err != nil || ch.Kind != "text" {
		mmError(w, 400, "Писать можно только в текстовые каналы z228.")
		return
	}
	if len(req.Files) > 0 || strings.TrimSpace(req.Message) == "" {
		mmError(w, 400, "Введите текст сообщения. Загрузка файлов через Mattermost пока недоступна.")
		return
	}
	root := mmNumber(req.Root, 'p')
	if req.Root != "" {
		m, err := g.h.opts.Store.Message(r.Context(), root)
		if err != nil || m.ChannelID != id {
			mmError(w, 400, "Исходное сообщение не найдено в этом канале.")
			return
		}
	}
	nonce := req.Pending
	if nonce == "" {
		nonce = randomHex(12)
	}
	result, err := ms.command(r.Context(), &inMsg{Type: "send", ChannelID: id, Text: req.Message, ReplyTo: root, Nonce: nonce}, func(m mmObject) bool {
		return mmString(m, "type") == "message" && mmString(m, "nonce") == nonce && mmString(m, "from") == ms.s.id
	})
	if err != nil {
		mmError(w, 400, err.Error())
		return
	}
	var msg store.Message
	_ = json.Unmarshal([]byte(mmMarshal(result["message"])), &msg)
	post := g.post(msg)
	post["pending_post_id"] = req.Pending
	mmJSON(w, 201, post)
}
func (g *mattermost) editPost(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	m, ok := g.readablePost(w, r, ms)
	if !ok {
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if !mmDecode(w, r, &req) {
		return
	}
	if m.Author != ms.s.nickname {
		mmError(w, 403, "Редактировать можно только свои сообщения.")
		return
	}
	_, err := ms.command(r.Context(), &inMsg{Type: "edit", ID: m.ID, Text: req.Message}, func(v mmObject) bool {
		var p store.Message
		_ = json.Unmarshal([]byte(mmMarshal(v["message"])), &p)
		return mmString(v, "type") == "message-update" && p.ID == m.ID
	})
	if err != nil {
		mmError(w, 400, err.Error())
		return
	}
	m, err = g.h.opts.Store.Message(r.Context(), m.ID)
	if err != nil {
		mmError(w, 404, "Сообщение не найдено.")
		return
	}
	mmJSON(w, 200, g.post(m))
}
func (g *mattermost) deletePost(w http.ResponseWriter, r *http.Request, ms *mmSession) {
	m, ok := g.readablePost(w, r, ms)
	if !ok {
		return
	}
	_, err := ms.command(r.Context(), &inMsg{Type: "delete", ID: m.ID}, func(v mmObject) bool {
		n, _ := v["id"].(float64)
		return mmString(v, "type") == "message-delete" && int64(n) == m.ID
	})
	if err != nil {
		mmError(w, 403, err.Error())
		return
	}
	mmJSON(w, 200, mmObject{"status": "OK"})
}
