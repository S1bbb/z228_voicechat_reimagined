package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const gitLabSetting = "gitlab_integration"

type gitLabConfig struct {
	ChannelID int64  `json:"channelId"`
	Token     string `json:"token"`
}

func (h *Hub) gitLabConfig(ctx context.Context) gitLabConfig {
	var cfg gitLabConfig
	if raw, ok, err := h.opts.Store.GetSetting(ctx, gitLabSetting); err == nil && ok {
		_ = json.Unmarshal([]byte(raw), &cfg)
	}
	return cfg
}

func (h *Hub) handleGitLabSettings(s *session, m *inMsg) {
	ctx := context.Background()
	h.featureMu.Lock()
	defer h.featureMu.Unlock()
	cfg := h.gitLabConfig(ctx)
	if m.Type == "gitlab-save" {
		if m.ChannelID == 0 {
			cfg = gitLabConfig{}
		} else {
			ch, err := h.opts.Store.Channel(ctx, m.ChannelID)
			if err != nil || ch.Kind != "text" {
				s.sendError("Выберите текстовый канал для GitLab.")
				return
			}
			cfg.ChannelID = ch.ID
			if cfg.Token == "" || m.Value {
				cfg.Token = randomHex(24)
			}
		}
		raw, _ := json.Marshal(cfg)
		if err := h.opts.Store.SetSetting(ctx, gitLabSetting, string(raw)); err != nil {
			s.sendError("Не удалось сохранить интеграцию.")
			return
		}
	}
	s.send("gitlab-settings", map[string]any{"channelId": cfg.ChannelID, "token": cfg.Token, "saved": m.Type == "gitlab-save"})
}

// HandleGitLab принимает уведомления project webhook с X-Gitlab-Token.
func (h *Hub) HandleGitLab(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	cfg := h.gitLabConfig(ctx)
	provided := sha256.Sum256([]byte(r.Header.Get("X-Gitlab-Token")))
	expected := sha256.Sum256([]byte(cfg.Token))
	if cfg.ChannelID == 0 || cfg.Token == "" || subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
		http.Error(w, "invalid webhook token", http.StatusUnauthorized)
		return
	}
	ch, err := h.opts.Store.Channel(ctx, cfg.ChannelID)
	if err != nil || ch.Kind != "text" {
		http.Error(w, "channel unavailable", http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "invalid webhook body", http.StatusRequestEntityTooLarge)
		return
	}
	var payload gitLabEvent
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid webhook JSON", http.StatusBadRequest)
		return
	}
	text := payload.message()
	if text == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	event := r.Header.Get("Idempotency-Key")
	if event == "" {
		event = r.Header.Get("X-Gitlab-Event-UUID")
	}
	if event == "" || len(event) > 100 {
		sum := sha256.Sum256(body)
		event = hex.EncodeToString(sum[:])
	}
	h.featureMu.Lock()
	if h.gitLabConfig(ctx) != cfg {
		h.featureMu.Unlock()
		http.Error(w, "webhook settings changed", http.StatusConflict)
		return
	}
	msg, inserted, err := h.opts.Store.RecordGitLab(ctx, event, ch.ID, text)
	h.featureMu.Unlock()
	if err != nil {
		http.Error(w, "message storage failed", http.StatusInternalServerError)
		return
	}
	if inserted {
		h.broadcastIn(ch.ID, "message", map[string]any{"message": msg, "from": "gitlab"}, nil)
	}
	w.WriteHeader(http.StatusNoContent)
}

type gitLabEvent struct {
	Kind    string `json:"object_kind"`
	Ref     string `json:"ref"`
	Commits int    `json:"total_commits_count"`
	Project struct {
		Name string `json:"path_with_namespace"`
		URL  string `json:"web_url"`
	} `json:"project"`
	Object struct {
		Title  string `json:"title"`
		Action string `json:"action"`
		Status string `json:"status"`
		Ref    string `json:"ref"`
		URL    string `json:"url"`
		IID    int    `json:"iid"`
		ID     int    `json:"id"`
	} `json:"object_attributes"`
}

func (e gitLabEvent) message() string {
	var headline string
	link := e.Object.URL
	switch e.Kind {
	case "push", "tag_push":
		ref := strings.TrimPrefix(strings.TrimPrefix(e.Ref, "refs/heads/"), "refs/tags/")
		headline = fmt.Sprintf("Push · %s · коммитов: %d", gitLabText(ref), e.Commits)
	case "merge_request":
		headline = fmt.Sprintf("Merge request !%d · %s · %s", e.Object.IID, gitLabText(e.Object.Title), gitLabText(e.Object.Action))
	case "pipeline":
		headline = fmt.Sprintf("Pipeline #%d · %s · %s", e.Object.ID, gitLabText(e.Object.Ref), gitLabText(e.Object.Status))
		if link == "" && e.Object.ID > 0 {
			link = fmt.Sprintf("%s/-/pipelines/%d", strings.TrimRight(e.Project.URL, "/"), e.Object.ID)
		}
	case "issue":
		headline = fmt.Sprintf("Issue #%d · %s · %s", e.Object.IID, gitLabText(e.Object.Title), gitLabText(e.Object.Action))
	default:
		return ""
	}
	if link == "" {
		link = e.Project.URL
	}
	text := gitLabText(e.Project.Name) + "\n" + headline
	if u, err := url.Parse(link); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil && !strings.ContainsAny(link, " \t\r\n") {
		text += "\n" + link
	}
	return clampText(strings.TrimSpace(text))
}

func gitLabText(value string) string {
	s := strings.ReplaceAll(strings.Join(strings.Fields(value), " "), "@", "＠")
	if chars := []rune(s); len(chars) > 160 {
		return string(chars[:160]) + "…"
	}
	return s
}
