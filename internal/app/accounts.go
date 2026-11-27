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
const gitLabSessionCookie = "z228_gitlab_session"

type accountLogin struct {
	nick, token, newHash string
	legacy, oauth        bool
}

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

func (h *Hub) accountCredentials(ctx context.Context, s *session, m *inMsg, clientID string) (accountLogin, string) {
	st := h.opts.Store
	if m.GitLabLogin {
		nick, err := st.AccountSession(ctx, s.oauthCookie)
		if h.oauth == nil || err != nil {
			return accountLogin{}, "Войдите через GitLab ещё раз."
		}
		return accountLogin{nick: nick, token: s.oauthCookie, oauth: true}, ""
	}
	nick, ok := normalizeNick(m.Nickname)
	if !ok {
		return accountLogin{}, "Ник должен содержать от 1 до 32 символов."
	}
	if m.AccountToken != "" {
		if real, err := st.AccountSession(ctx, m.AccountToken); err == nil && strings.EqualFold(nick, real) {
			return accountLogin{nick: real, token: m.AccountToken}, ""
		}
	}
	if !validAccountPassword(m.AccountPassword) {
		return accountLogin{}, "Введите пароль аккаунта. Минимум 10 символов."
	}
	if h.guard.blocked(s.ip) {
		return accountLogin{}, "Слишком много попыток входа. Попробуйте через 15 минут."
	}
	select {
	case h.passwordSlots <- struct{}{}:
		defer func() { <-h.passwordSlots }()
	default:
		return accountLogin{}, "Сервер занят проверкой паролей. Попробуйте ещё раз."
	}
	account, err := st.Account(ctx, nick)
	if m.RegisterAccount {
		if !errors.Is(err, store.ErrNotFound) {
			return accountLogin{}, "Этот ник уже используется. Войдите с паролем аккаунта."
		}
		real, known, err := st.MemberNick(ctx, nick)
		legacy := known && st.LegacyDevice(ctx, nick, clientID)
		if err != nil || known && !legacy {
			return accountLogin{}, "У этого ника есть история. Попросите администратора задать пароль."
		}
		if legacy {
			nick = real
		}
		return accountLogin{nick: nick, newHash: hashAccountPassword(m.AccountPassword), legacy: legacy}, ""
	}
	if err != nil || !verifyAccountPassword(m.AccountPassword, account.Password) {
		h.guard.fail(s.ip)
		return accountLogin{}, "Неверный ник или пароль. Если у вас ещё нет аккаунта, зарегистрируйтесь."
	}
	return accountLogin{nick: account.Nick}, ""
}

func (h *Hub) completeAccount(ctx context.Context, login *accountLogin) error {
	if login.token != "" {
		return nil
	}
	if login.newHash != "" {
		if err := h.opts.Store.CreatePasswordAccount(ctx, login.nick, login.newHash, login.legacy); err != nil {
			return err
		}
	}
	login.token = randomHex(32)
	return h.opts.Store.AddAccountSession(ctx, login.nick, login.token, time.Now().Add(accountSessionTTL))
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
	h.mu.Unlock()
	if target != nil {
		target.send("kicked", map[string]any{"reason": "account", "message": "Пароль аккаунта изменён. Войдите снова."})
		target.closeAfterFlush()
	}
}
