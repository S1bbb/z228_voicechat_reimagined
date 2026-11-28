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

const accountSessionTTL = 30 * 24 * time.Hour

func validAccountPassword(password string) bool {
	return len(password) <= 256 && utf8.RuneCountInString(password) >= 10 && strings.TrimSpace(password) != ""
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

// A legacy nickname can still sign in, but only a verified account activates its role.
func (h *Hub) accountLogin(ctx context.Context, s *session, m *inMsg) (nick, token, message string) {
	nick, ok := normalizeNick(m.Nickname)
	if !ok {
		return "", "", "Ник должен содержать от 1 до 32 символов."
	}
	account, err := h.opts.Store.Account(ctx, nick)
	if errors.Is(err, store.ErrNotFound) {
		return nick, "", ""
	}
	if err != nil {
		return "", "", "Не удалось проверить аккаунт."
	}
	if real, err := h.opts.Store.AccountSession(ctx, m.AccountToken); err == nil && strings.EqualFold(real, account.Nick) {
		return account.Nick, m.AccountToken, ""
	}
	if !validAccountPassword(m.AccountPassword) {
		return "", "", "Введите пароль аккаунта."
	}
	if h.guard.blocked(s.ip) {
		return "", "", "Слишком много попыток входа. Попробуйте через 15 минут."
	}
	select {
	case h.passwordSlots <- struct{}{}:
		defer func() { <-h.passwordSlots }()
	default:
		return "", "", "Сервер занят проверкой паролей. Попробуйте ещё раз."
	}
	if !verifyAccountPassword(m.AccountPassword, account.Password) {
		h.guard.fail(s.ip)
		return "", "", "Неверный пароль аккаунта."
	}
	return account.Nick, "", ""
}

func (h *Hub) resetAccountPassword(s *session, m *inMsg) {
	nick, ok := normalizeNick(m.Name)
	if !ok || !validAccountPassword(m.AccountPassword) || !s.allow(3) {
		s.sendError("Укажите ник и новый пароль от 10 символов, не более 256 байт.")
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
	h.mu.Lock()
	target := h.byNick[strings.ToLower(nick)]
	if target != nil {
		target.accountVerified = false
	}
	h.mu.Unlock()
	if target != nil {
		target.send("kicked", map[string]any{"reason": "account", "message": "Пароль аккаунта изменён. Войдите снова."})
		target.closeAfterFlush()
	}
}
