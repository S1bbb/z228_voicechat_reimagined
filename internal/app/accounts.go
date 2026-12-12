package app

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"zalupa228local/internal/store"
)

const passwordPrompt = "Введите пароль аккаунта."

const accountSessionTTL = 30 * 24 * time.Hour

func validAccountPassword(password string) bool {
	return len(password) <= 256 && utf8.RuneCountInString(password) >= 4 && strings.TrimSpace(password) != ""
}

func passwordDigest(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, 32)
}

func hashAccountPassword(password string) string {
	salt, _ := hex.DecodeString(randomHex(16))
	return "argon2id:v1:" + hex.EncodeToString(salt) + hex.EncodeToString(passwordDigest(password, salt))
}

func verifyAccountPassword(password, stored string) bool {
	payload, ok := strings.CutPrefix(stored, "argon2id:v1:")
	data, err := hex.DecodeString(payload)
	return ok && err == nil && len(data) == 48 && subtle.ConstantTimeCompare(passwordDigest(password, data[:16]), data[16:]) == 1
}

func (h *Hub) registrationPassword(ctx context.Context, s *session, nick, password string) (string, string) {
	st := h.opts.Store
	if retired, err := st.Retired(ctx, nick); err != nil || retired {
		return "", "Этот ник недоступен. Выберите другой."
	}
	_, accountErr := st.Account(ctx, nick)
	_, known, memberErr := st.MemberNick(ctx, nick)
	roleID, _, roleErr := st.ChannelRole(ctx, nick)
	if (accountErr != nil && !errors.Is(accountErr, store.ErrNotFound)) || memberErr != nil || roleErr != nil {
		return "", "Не удалось проверить доступность ника."
	}
	if accountErr == nil || known || roleID != 0 {
		return "", "Этот ник уже используется. Войдите под ним или выберите другой."
	}
	return h.newPasswordHash(s, password)
}

func (h *Hub) newPasswordHash(s *session, password string) (string, string) {
	if !validAccountPassword(password) {
		return "", "Пароль должен содержать от 4 символов, не более 256 байт."
	}
	if h.guard.blocked(s.ip) {
		return "", "Слишком много попыток входа. Попробуйте через 15 минут."
	}
	select {
	case h.passwordSlots <- struct{}{}:
		defer func() { <-h.passwordSlots }()
		return hashAccountPassword(password), ""
	default:
		return "", "Сервер занят проверкой паролей. Попробуйте ещё раз."
	}
}

// Missing accounts require a separate, device-bound first-password step.
func (h *Hub) accountLogin(ctx context.Context, s *session, m *inMsg) (nick, token string, verified bool, message string) {
	nick, ok := normalizeNick(m.Nickname)
	if !ok {
		return "", "", false, "Ник должен содержать от 1 до 32 символов."
	}
	account, err := h.opts.Store.Account(ctx, nick)
	if errors.Is(err, store.ErrNotFound) {
		return nick, "", false, ""
	}
	if err != nil {
		return "", "", false, "Не удалось проверить аккаунт."
	}
	if real, err := h.opts.Store.AccountSession(ctx, m.AccountToken); err == nil && strings.EqualFold(real, account.Nick) {
		return account.Nick, m.AccountToken, true, ""
	}
	if m.AccountPassword == "" {
		return "", "", false, passwordPrompt
	}
	if !validAccountPassword(m.AccountPassword) {
		return "", "", false, "Неверный пароль аккаунта."
	}
	if h.guard.blocked(s.ip) {
		return "", "", false, "Слишком много попыток входа. Попробуйте через 15 минут."
	}
	select {
	case h.passwordSlots <- struct{}{}:
		defer func() { <-h.passwordSlots }()
	default:
		return "", "", false, "Сервер занят проверкой паролей. Попробуйте ещё раз."
	}
	if !verifyAccountPassword(m.AccountPassword, account.Password) {
		h.guard.fail(s.ip)
		return "", "", false, "Неверный пароль аккаунта."
	}
	return account.Nick, "", true, ""
}

func (h *Hub) changeOwnPassword(s *session, m *inMsg) {
	if !s.allow(3) || h.guard.blocked(s.ip) {
		s.sendError("Слишком много попыток. Попробуйте позже.")
		return
	}
	if !validAccountPassword(m.AccountPassword) || m.Password == m.AccountPassword {
		s.sendError("Придумайте другой пароль от 4 символов, не более 256 байт.")
		return
	}
	h.accountMu.Lock()
	defer h.accountMu.Unlock()
	ctx := context.Background()
	h.mu.Lock()
	verified := h.sessions[s.id] == s && s.accountVerified
	h.mu.Unlock()
	if !verified {
		s.sendError("Войдите в аккаунт заново.")
		return
	}
	_, _, authenticated, message := h.accountLogin(ctx, s, &inMsg{Nickname: s.nickname, AccountPassword: m.Password})
	if message != "" {
		s.sendError(message)
		return
	}
	if !authenticated {
		s.sendError("Войдите в аккаунт заново.")
		return
	}
	hash, message := h.newPasswordHash(s, m.AccountPassword)
	if message != "" {
		s.sendError(message)
		return
	}
	if err := h.opts.Store.ChangeAccountPassword(ctx, s.nickname, hash, s.accountToken); err != nil {
		s.sendError("Не удалось сменить пароль.")
		return
	}
	h.endPasswordSessions(s.nickname, s)
	s.send("account-password-changed", nil)
}

func (h *Hub) resetAccountPassword(s *session, m *inMsg) {
	nick, ok := normalizeNick(m.Name)
	if !ok || !validAccountPassword(m.AccountPassword) || !s.allow(3) {
		s.sendError("Укажите ник и новый пароль от 4 символов, не более 256 байт.")
		return
	}
	select {
	case h.passwordSlots <- struct{}{}:
		defer func() { <-h.passwordSlots }()
	default:
		s.sendError("Сервер занят проверкой паролей. Попробуйте ещё раз.")
		return
	}
	hash := hashAccountPassword(m.AccountPassword)
	h.accountMu.Lock()
	defer h.accountMu.Unlock()
	if err := h.opts.Store.SetAccountPassword(context.Background(), nick, hash); err != nil {
		s.sendError("Не удалось задать пароль. Проверьте ник участника.")
		return
	}
	s.send("account-password-saved", map[string]any{"name": nick})
	h.endPasswordSessions(nick, nil)
}

func (h *Hub) endPasswordSessions(nick string, keep *session) {
	h.mu.Lock()
	targets := h.sessionsForNickLocked(nick)
	for _, target := range targets {
		if target != keep {
			target.accountVerified = false
		}
	}
	h.mu.Unlock()
	for _, target := range targets {
		if target == keep {
			continue
		}
		target.send("kicked", map[string]any{"reason": "account", "message": "Пароль аккаунта изменён. Войдите снова."})
		target.closeAfterFlush()
	}
}
