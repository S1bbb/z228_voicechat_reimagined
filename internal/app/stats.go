package app

import (
	"context"
	"log"
	"time"
)

// Статистика голосовых каналов: каждая посиделка в канале — строка voice_sessions.
// Раз в минуту продлеваем идущие сессии, чтобы при падении сервера терялось не больше минуты.

const voiceTouchEvery = time.Minute

func offerYearRecap(now time.Time) bool {
	start := time.Date(2026, 12, 30, 0, 0, 0, 0, time.FixedZone("MSK", 3*3600))
	return !now.Before(start)
}

func (h *Hub) sendYearRecap(s *session) {
	// Гостевой ник не подтверждает право на историю этого аккаунта.
	h.mu.Lock()
	nick := ""
	if h.sessions[s.id] == s && s.accountVerified {
		nick = s.nickname
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	recap, err := h.opts.Store.YearRecap(ctx, nick, time.Now())
	if err != nil {
		log.Printf("year recap: %v", err)
		s.send("year-recap", map[string]any{"error": true})
		return
	}
	s.send("year-recap", map[string]any{"recap": recap})
}

// trackVoice — человек теперь в голосовом канале ch (0 — вышел из голоса).
func (h *Hub) trackVoice(s *session, ch int64, name string) {
	h.mu.Lock()
	if s.vsCh == ch {
		h.mu.Unlock()
		return
	}
	oldID := s.vsID
	s.vsID, s.vsCh = 0, ch
	h.mu.Unlock()

	ctx := context.Background()
	st := h.opts.Store
	now := time.Now().UnixMilli()
	if oldID != 0 {
		if err := st.VoiceEnd(ctx, oldID, now); err != nil {
			log.Printf("статистика: %v", err)
		}
	}
	if ch == 0 || s.nickname == "" {
		return
	}
	id, err := st.VoiceStart(ctx, s.nickname, ch, name, now)
	if err != nil {
		log.Printf("статистика: %v", err)
		return
	}
	h.mu.Lock()
	ok := s.vsCh == ch && s.vsID == 0
	if ok {
		s.vsID = id
	}
	h.mu.Unlock()
	if !ok { // пока писали, человек уже ушёл или перешёл
		_ = st.VoiceEnd(ctx, id, now)
	}
}

// activeVoice — id идущих сессий.
func (h *Hub) activeVoice() map[int64]bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := map[int64]bool{}
	for _, s := range h.sessions {
		if s.vsID != 0 {
			ids[s.vsID] = true
		}
	}
	return ids
}

func (h *Hub) voiceTouchLoop() {
	t := time.NewTicker(voiceTouchEvery)
	defer t.Stop()
	for range t.C {
		now := time.Now().UnixMilli()
		for id := range h.activeVoice() {
			_ = h.opts.Store.VoiceTouch(context.Background(), id, now)
		}
	}
}

// sendVoiceStats — «voice-stats» {ttl: за сколько секунд, 0 — за всё время}.
func (h *Hub) sendVoiceStats(s *session, ttl int64) {
	now := time.Now().UnixMilli()
	var since int64
	if ttl > 0 {
		since = now - ttl*1000
	}
	ctx := context.Background()
	channels, _, _ := h.channelState(ctx)
	visible := map[int64]bool{}
	for _, ch := range h.visibleChannels(ctx, s, channels) {
		if ch.Kind == "voice" {
			visible[ch.ID] = true
		}
	}
	st, err := h.opts.Store.VoiceStats(ctx, since, now, h.activeVoice(), visible)
	if err != nil {
		log.Printf("статистика: %v", err)
		s.sendError("Не удалось посчитать статистику.")
		return
	}
	s.send("voice-stats", map[string]any{"ttl": ttl, "stats": st})
}
