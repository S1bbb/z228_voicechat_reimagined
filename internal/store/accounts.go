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
	password TEXT NOT NULL DEFAULT '',
	gitlab_subject TEXT UNIQUE
);
CREATE TABLE IF NOT EXISTS account_sessions (
	token_hash TEXT PRIMARY KEY,
	nick_key TEXT NOT NULL REFERENCES accounts(nick_key) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS account_sessions_nick ON account_sessions(nick_key);
CREATE INDEX IF NOT EXISTS account_sessions_expiry ON account_sessions(expires_at);
`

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

func (s *Store) LegacyDevice(ctx context.Context, nick, id string) bool {
	rows, err := s.db.QueryContext(ctx, `SELECT nick FROM invite_clients WHERE client_id=?`, id)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var real string
		if rows.Scan(&real) == nil && strings.EqualFold(real, nick) {
			return true
		}
	}
	return false
}

func (s *Store) CreatePasswordAccount(ctx context.Context, nick, password string, legacy bool) error {
	key := strings.ToLower(nick)
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO accounts(nick_key,nick,password)
		SELECT ?,?,? WHERE ? OR NOT EXISTS (SELECT 1 FROM members WHERE nick_key=?)`, key, nick, password, legacy, key)
	if err != nil {
		return err
	}
	if count, _ := res.RowsAffected(); count == 0 {
		return ErrForbidden
	}
	return nil
}

func (s *Store) GitLabAccount(ctx context.Context, subject string, candidates []string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var nick string
	err = tx.QueryRowContext(ctx, `SELECT nick FROM accounts WHERE gitlab_subject=?`, subject).Scan(&nick)
	if err == nil {
		return nick, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	for _, nick := range candidates {
		key := strings.ToLower(nick)
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO accounts(nick_key,nick,gitlab_subject)
			SELECT ?,?,? WHERE NOT EXISTS(SELECT 1 FROM members WHERE nick_key=?)`, key, nick, subject, key)
		if err != nil {
			return "", err
		}
		if count, _ := res.RowsAffected(); count == 1 {
			return nick, tx.Commit()
		}
	}
	return "", ErrForbidden
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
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
