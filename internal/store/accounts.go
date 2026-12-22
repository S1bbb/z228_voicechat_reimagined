package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const schemaAccounts = `
CREATE TABLE IF NOT EXISTS accounts (
	nick_key TEXT PRIMARY KEY,
	nick TEXT NOT NULL,
	password TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS account_sessions (
	token_hash TEXT PRIMARY KEY,
	nick_key TEXT NOT NULL REFERENCES accounts(nick_key) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS account_sessions_nick ON account_sessions(nick_key);
CREATE INDEX IF NOT EXISTS account_sessions_expiry ON account_sessions(expires_at);
CREATE TABLE IF NOT EXISTS account_access (
	nick_key TEXT PRIMARY KEY REFERENCES accounts(nick_key) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS device_access (
	client_id TEXT NOT NULL,
	nick_key TEXT NOT NULL,
	PRIMARY KEY(client_id, nick_key)
);
CREATE INDEX IF NOT EXISTS device_access_nick ON device_access(nick_key);
CREATE TABLE IF NOT EXISTS member_admissions (
	nick_key TEXT PRIMARY KEY,
	client_id TEXT NOT NULL,
	invite_code TEXT NOT NULL
);
`

func (s *Store) AdmissionDevice(ctx context.Context, nick string) (string, error) {
	var clientID string
	err := s.db.QueryRowContext(ctx, `SELECT client_id FROM member_admissions WHERE nick_key=?`, strings.ToLower(nick)).Scan(&clientID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return clientID, err
}

func (s *Store) HasInviteAccess(ctx context.Context, clientID, nick string, verified bool) (bool, error) {
	var allowed bool
	key := strings.ToLower(nick)
	err := s.db.QueryRowContext(ctx, `SELECT (? AND EXISTS(SELECT 1 FROM account_access WHERE nick_key=?))
		OR EXISTS(SELECT 1 FROM device_access WHERE client_id=? AND nick_key=?)`,
		verified, key, clientID, key).Scan(&allowed)
	return allowed, err
}

func (s *Store) GrantInviteAccess(ctx context.Context, clientID, nick, inviteCode string, verified, accepted bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := strings.ToLower(nick)
	if accepted {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO member_admissions(nick_key,client_id,invite_code)
			VALUES(?,?,?)`, key, clientID, inviteCode); err != nil {
			return err
		}
	}
	if verified {
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO account_access(nick_key) VALUES(?)`, key)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO device_access(client_id,nick_key) VALUES(?,?)`, clientID, key)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

type Account struct {
	Nick     string
	Password string
}

func (s *Store) Account(ctx context.Context, nick string) (Account, error) {
	var a Account
	err := s.db.QueryRowContext(ctx, `SELECT nick,password FROM accounts WHERE nick_key=?`, strings.ToLower(nick)).Scan(&a.Nick, &a.Password)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return a, err
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Store) CreatePasswordAccount(ctx context.Context, nick, password, token string, expires time.Time, admitted bool, clientID, inviteCode string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := strings.ToLower(nick)
	if _, err := tx.ExecContext(ctx, `INSERT INTO accounts(nick_key,nick,password) VALUES(?,?,?)`, key, nick, password); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO account_sessions(token_hash,nick_key,expires_at) VALUES(?,?,?)`,
		tokenHash(token), key, expires.UnixMilli()); err != nil {
		return err
	}
	if admitted {
		if _, err := tx.ExecContext(ctx, `INSERT INTO account_access(nick_key) VALUES(?)`, key); err != nil {
			return err
		}
	}
	if clientID != "" {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO member_admissions(nick_key,client_id,invite_code)
			VALUES(?,?,?)`, key, clientID, inviteCode); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) AddAccountSession(ctx context.Context, nick, token string, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM account_sessions WHERE expires_at<=?`, nowMs()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO account_sessions(token_hash,nick_key,expires_at) VALUES(?,?,?)`, tokenHash(token), strings.ToLower(nick), expires.UnixMilli())
	return err
}

func (s *Store) AccountSession(ctx context.Context, token string) (string, error) {
	if len(token) != 64 {
		return "", ErrNotFound
	}
	var nick string
	err := s.db.QueryRowContext(ctx, `SELECT a.nick FROM account_sessions t JOIN accounts a USING(nick_key)
		WHERE t.token_hash=? AND t.expires_at>?`, tokenHash(token), nowMs()).Scan(&nick)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return nick, err
}

func (s *Store) DeleteAccountSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM account_sessions WHERE token_hash=?`, tokenHash(token))
	return err
}

func (s *Store) SetAccountPassword(ctx context.Context, nick, password string) error {
	return s.ChangeAccountPassword(ctx, nick, password, "")
}

// ChangeAccountPassword keeps only the session that requested the change.
func (s *Store) ChangeAccountPassword(ctx context.Context, nick, password, keepToken string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := strings.ToLower(nick)
	res, err := tx.ExecContext(ctx, `INSERT INTO accounts(nick_key,nick,password) SELECT nick_key,nick,? FROM members WHERE nick_key=?
		ON CONFLICT(nick_key) DO UPDATE SET password=excluded.password`, password, key)
	if err != nil {
		return err
	}
	if count, _ := res.RowsAffected(); count == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_sessions WHERE nick_key=? AND token_hash<>?`, key, tokenHash(keepToken)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO account_access(nick_key)
		SELECT nick_key FROM device_access WHERE nick_key=?`, key); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) SetBannerColor(ctx context.Context, nick, color string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE accounts SET banner_color=? WHERE nick_key=?", color, strings.ToLower(nick))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) BannerColors(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT nick_key, banner_color FROM accounts WHERE banner_color<>''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	colors := make(map[string]string)
	for rows.Next() {
		var nick, color string
		if err := rows.Scan(&nick, &color); err != nil {
			return nil, err
		}
		colors[nick] = color
	}
	return colors, rows.Err()
}

func (s *Store) SetBannerImage(ctx context.Context, nick, url string) error {
	res, err := s.db.ExecContext(ctx, "UPDATE accounts SET banner_url=? WHERE nick_key=?", url, strings.ToLower(nick))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
func (s *Store) BannerImages(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT nick_key,banner_url FROM accounts WHERE banner_url<>''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	images := make(map[string]string)
	for rows.Next() {
		var nick, url string
		if err := rows.Scan(&nick, &url); err != nil {
			return nil, err
		}
		images[nick] = url
	}
	return images, rows.Err()
}
