package app

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log"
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

func (h *Hub) registrationPassword(ctx context.Context, s *session, nick, password string) (string, string) {
	st := h.opts.Store
	_, accountErr := st.Account(ctx, nick)
	_, known, memberErr := st.MemberNick(ctx, nick)
	roleID, _, roleErr := st.ChannelRole(ctx, nick)
	if (accountErr != nil && !errors.Is(accountErr, store.ErrNotFound)) || memberErr != nil || roleErr != nil {
		return "", "Не удалось проверить доступность ника."
	}
	if accountErr == nil || known || roleID != 0 {
		return "", "Этот ник уже используется. Войдите под ним или выберите другой."
	}
	if password == "" {
		return "", ""
	}
	if !validAccountPassword(password) {
		return "", "Пароль должен содержать от 10 символов, не более 256 байт."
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

// A legacy nickname can still sign in, but only a verified account activates its role.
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
	if !validAccountPassword(m.AccountPassword) {
		return "", "", false, "Введите пароль аккаунта."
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

func (h *Hub) createOwnPassword(s *session, password string) {
	if !validAccountPassword(password) || !s.allow(3) {
		s.sendError("Укажите пароль от 10 символов, не более 256 байт.")
		return
	}
	select {
	case h.passwordSlots <- struct{}{}:
		defer func() { <-h.passwordSlots }()
	default:
		s.sendError("Сервер занят проверкой паролей. Попробуйте ещё раз.")
		return
	}
	hash := hashAccountPassword(password)
	h.accountMu.Lock()
	defer h.accountMu.Unlock()
	ctx := context.Background()
	st := h.opts.Store
	owner, err := st.AdmissionDevice(ctx, s.nickname)
	if err != nil {
		s.sendError("Не удалось проверить доступ к аккаунту.")
		return
	}
	h.mu.Lock()
	if h.sessions[s.id] != s || s.accountVerified || owner != s.clientID {
		h.mu.Unlock()
		s.sendError("Задать первый пароль можно с устройства, на котором вы приняли приглашение.")
		return
	}
	token := randomHex(32)
	if err := st.CreatePasswordAccount(ctx, s.nickname, hash, token, time.Now().Add(accountSessionTTL), true, "", ""); err != nil {
		h.mu.Unlock()
		log.Printf("set own account password: %v", err)
		s.sendError("Не удалось задать пароль аккаунта.")
		return
	}
	s.accountVerified = true
	s.accountToken = token
	h.mu.Unlock()
	s.send("account-password-created", map[string]any{"accountToken": token})
	h.broadcastChannels()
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
	targets := h.sessionsForNickLocked(nick)
	for _, target := range targets {
		target.accountVerified = false
	}
	h.mu.Unlock()
	for _, target := range targets {
		target.send("kicked", map[string]any{"reason": "account", "message": "Пароль аккаунта изменён. Войдите снова."})
		target.closeAfterFlush()
	}
}
