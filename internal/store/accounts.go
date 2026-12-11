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
`

func (s *Store) HasInviteAccess(ctx context.Context, clientID, nick string, verified bool) (bool, error) {
	var allowed bool
	key := strings.ToLower(nick)
	err := s.db.QueryRowContext(ctx, `SELECT (? AND EXISTS(SELECT 1 FROM account_access WHERE nick_key=?))
		OR EXISTS(SELECT 1 FROM device_access WHERE client_id=? AND nick_key=?)`,
		verified, key, clientID, key).Scan(&allowed)
	return allowed, err
}

func (s *Store) GrantInviteAccess(ctx context.Context, clientID, nick string, verified bool) error {
	key := strings.ToLower(nick)
	if verified {
		_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO account_access(nick_key) VALUES(?)`, key)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO device_access(client_id,nick_key) VALUES(?,?)`, clientID, key)
	return err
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

func (s *Store) CreatePasswordAccount(ctx context.Context, nick, password, token string, expires time.Time, admitted bool) error {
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
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_sessions WHERE nick_key=?`, key); err != nil {
		return err
	}
	return tx.Commit()
}
