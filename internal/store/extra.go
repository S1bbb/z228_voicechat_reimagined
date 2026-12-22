package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// Таблицы и столбцы, добавленные после первой версии. CREATE … IF NOT EXISTS безопасно повторять,
// а ALTER TABLE ADD COLUMN — нет, поэтому столбцы добавляем с проверкой (migrate).
const schemaExtra = `
CREATE TABLE IF NOT EXISTS invite_clients(
	code      TEXT NOT NULL REFERENCES invites(code) ON DELETE CASCADE,
	client_id TEXT NOT NULL,
	nick      TEXT NOT NULL DEFAULT '',
	first_at  INTEGER NOT NULL,
	PRIMARY KEY(code, client_id)
);
CREATE TABLE IF NOT EXISTS retired_nicks(nick_key TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS bans(
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	nick       TEXT NOT NULL,              -- ник в нижнем регистре
	client_id  TEXT NOT NULL DEFAULT '',   -- браузер (может быть пустым — бан только по нику)
	created_by TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS members(
	nick_key   TEXT PRIMARY KEY,           -- ник в нижнем регистре
	nick       TEXT NOT NULL,
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS dm_members(
	channel_id INTEGER NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
	nick       TEXT NOT NULL,              -- ник в нижнем регистре
	PRIMARY KEY(channel_id, nick)
);
CREATE INDEX IF NOT EXISTS dm_members_nick ON dm_members(nick);
`

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaExtra+schemaStats+schemaMsgExtra+schemaChannelFeatures+schemaAccounts); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO account_access(nick_key)
		SELECT a.nick_key FROM accounts a JOIN members m USING(nick_key)
		JOIN invite_clients i ON i.nick=a.nick WHERE m.last_seen>=i.first_at`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO device_access(client_id,nick_key)
		SELECT i.client_id, m.nick_key FROM invite_clients i JOIN members m ON m.nick=i.nick
		WHERE m.last_seen>=i.first_at AND i.client_id NOT LIKE 'account:%' AND i.client_id NOT LIKE 'device:%'`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO member_admissions(nick_key,client_id,invite_code)
		SELECT d.nick_key, d.client_id, COALESCE((
			SELECT i.code FROM invite_clients i JOIN members m ON m.nick_key=d.nick_key
			WHERE i.client_id IN (d.client_id, 'device:'||d.client_id) AND i.nick=m.nick COLLATE NOCASE
			ORDER BY i.first_at, i.code LIMIT 1
		), '') FROM device_access d
		WHERE NOT EXISTS (SELECT 1 FROM device_access other WHERE other.nick_key=d.nick_key AND other.client_id<>d.client_id)`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO member_admissions(nick_key,client_id,invite_code)
		SELECT a.nick_key, '', i.code FROM account_access a
		JOIN invite_clients i ON i.client_id='account:'||a.nick_key
		ORDER BY i.first_at, i.code`); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO settings(key,value)
		SELECT 'invite_required','1' WHERE EXISTS(SELECT 1 FROM invites)`); err != nil {
		return err
	}
	for _, c := range append([]struct{ table, column, def string }{
		{"accounts", "banner_url", "TEXT NOT NULL DEFAULT ''"},
		{"accounts", "banner_color", "TEXT NOT NULL DEFAULT ''"},
		{"invites", "archived", "INTEGER NOT NULL DEFAULT 0"},
		{"invites", "max_uses", "INTEGER NOT NULL DEFAULT 0"}, // 0 — без ограничения, 1 — разовый
		{"invites", "expires_at", "INTEGER"},                  // NULL — бессрочный
		{"roles", "perms", "TEXT NOT NULL DEFAULT ''"},        // права через запятую
		{"roles", "label_visibility", "TEXT NOT NULL DEFAULT ''"},
		{"channels", "access", "TEXT NOT NULL DEFAULT ''"},
		{"channels", "folder_id", "INTEGER REFERENCES channels(id)"},
		{"channels", "voice_limit", "INTEGER NOT NULL DEFAULT 0 CHECK(voice_limit>=0)"},
		{"messages", "voice_invite", "INTEGER NOT NULL DEFAULT 0"},
	}, msgExtraColumns...) {
		has, err := s.hasColumn(ctx, c.table, c.column)
		if err != nil {
			return err
		}
		if !has {
			if _, err := s.db.ExecContext(ctx, "ALTER TABLE "+c.table+" ADD COLUMN "+c.column+" "+c.def); err != nil {
				return err
			}
		}
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO attachment_channels(url,channel_id)
		SELECT a.value->>'url',m.channel_id FROM messages m,json_each(m.attachments) a
		WHERE a.type='object' AND a.value->>'url' LIKE '/uploads/%'`)
	return err
}

func (s *Store) hasColumn(ctx context.Context, table, column string) (bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ---------- ключи: разовые и временные ----------

// InviteResult — итог проверки ключа при входе.
type InviteResult int

const (
	InviteOK InviteResult = iota
	InviteNotFound
	InviteExpired
	InviteUsedUp // разовый ключ уже привязан к другому человеку
)

// GetInvite — один ключ по коду.
func (s *Store) GetInvite(ctx context.Context, code string) (Invite, error) {
	list, err := s.Invites(ctx)
	if err != nil {
		return Invite{}, err
	}
	for _, in := range list {
		if in.Code == code {
			return in, nil
		}
	}
	return Invite{}, ErrNotFound
}

// UseInvite считает аккаунты и гостевые устройства отдельно, включая старые записи входа.
func (s *Store) UseInvite(ctx context.Context, code, clientID, nick string, verified bool) (InviteResult, error) {
	if code == "" {
		return InviteNotFound, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return InviteNotFound, err
	}
	defer tx.Rollback()
	var maxUses int
	var exp sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT max_uses, expires_at FROM invites WHERE code=?`, code).Scan(&maxUses, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return InviteNotFound, nil
	}
	if err != nil {
		return InviteNotFound, err
	}
	now := nowMs()
	if exp.Valid && exp.Int64 <= now {
		return InviteExpired, nil
	}
	var known int
	key := "device:" + clientID
	if verified {
		key = "account:" + strings.ToLower(nick)
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM invite_clients
		WHERE code=? AND ((client_id=? AND (? OR nick=? COLLATE NOCASE))
			OR (nick=? COLLATE NOCASE AND (? OR client_id=?)))`,
		code, key, verified || maxUses != 1, nick, nick, verified, clientID).Scan(&known); err != nil {
		return InviteNotFound, err
	}
	if known == 0 {
		if maxUses > 0 {
			var people int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM invite_clients WHERE code=?`, code).Scan(&people); err != nil {
				return InviteNotFound, err
			}
			if people >= maxUses {
				return InviteUsedUp, nil
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO invite_clients(code,client_id,nick,first_at) VALUES(?,?,?,?)`, code, key, nick, now); err != nil {
			return InviteNotFound, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE invites SET uses=uses+1, last_used_at=? WHERE code=?`, now, code); err != nil {
		return InviteNotFound, err
	}
	return InviteOK, tx.Commit()
}

// ---------- баны ----------

type Ban struct {
	ID        int64  `json:"id"`
	Nick      string `json:"nick"`
	CreatedBy string `json:"createdBy"`
	CreatedAt int64  `json:"createdAt"`
}

// AddBan records the ban and revokes the invite in the same transaction.
func (s *Store) AddBan(ctx context.Context, nick, clientID, by, inviteCode string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := strings.ToLower(nick)
	res, err := tx.ExecContext(ctx, `INSERT INTO bans(nick,client_id,created_by,created_at)
		SELECT ?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM bans WHERE nick=?)`, key, clientID, by, nowMs(), key)
	if err != nil {
		return err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if inserted == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM invites WHERE code=COALESCE(NULLIF(?, ''), (
		SELECT NULLIF(invite_code, '') FROM member_admissions WHERE nick_key=?
	), (
		SELECT code FROM invite_clients
		WHERE client_id=? OR nick=? COLLATE NOCASE
		   OR nick=(SELECT nick FROM members WHERE nick_key=?)
		ORDER BY first_at DESC, code LIMIT 1
	))`, inviteCode, key, "account:"+key, nick, key)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RemoveBan(ctx context.Context, id int64) (Member, error) {
	var key string
	err := s.db.QueryRowContext(ctx, `DELETE FROM bans WHERE id=? RETURNING nick`, id).Scan(&key)
	if err != nil {
		return Member{}, err
	}
	var m Member
	err = s.db.QueryRowContext(ctx, `SELECT nick,last_seen FROM members WHERE nick_key=?`, key).Scan(&m.Nickname, &m.LastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return Member{}, nil
	}
	return m, err
}

func (s *Store) Bans(ctx context.Context) ([]Ban, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT b.id, COALESCE(m.nick, b.nick), b.created_by, b.created_at
		FROM bans b LEFT JOIN members m ON m.nick_key=b.nick ORDER BY b.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ban{}
	for rows.Next() {
		var b Ban
		if err := rows.Scan(&b.ID, &b.Nick, &b.CreatedBy, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// IsBanned — забанен ли ник или браузер.
func (s *Store) IsBanned(ctx context.Context, nick, clientID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bans WHERE nick=? OR (client_id<>'' AND client_id=?)`,
		strings.ToLower(nick), clientID).Scan(&n)
	return n > 0, err
}

// ---------- участники (кто когда был в сети) ----------

type Member struct {
	Nickname string `json:"nickname"`
	LastSeen int64  `json:"lastSeen"`
}

// Seen отмечает, что ник сейчас в сети (вход или выход).
func (s *Store) Seen(ctx context.Context, nick string) (Member, error) {
	now := nowMs()
	res, err := s.db.ExecContext(ctx, `INSERT INTO members(nick_key,nick,first_seen,last_seen)
		SELECT ?1,?2,?3,?4 WHERE NOT EXISTS (SELECT 1 FROM bans WHERE nick=?1)
		AND NOT EXISTS (SELECT 1 FROM retired_nicks WHERE nick_key=?1)
		ON CONFLICT(nick_key) DO UPDATE SET nick=excluded.nick, last_seen=excluded.last_seen`,
		strings.ToLower(nick), nick, now, now)
	if err == nil {
		if n, e := res.RowsAffected(); e != nil || n == 0 {
			return Member{}, ErrNotFound
		}
	}
	return Member{Nickname: nick, LastSeen: now}, err
}

// Members — кто бывал на сервере, свежие сначала (без забаненных).
func (s *Store) Members(ctx context.Context, limit int) ([]Member, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT nick, last_seen FROM members
		WHERE nick_key NOT IN (SELECT nick FROM bans) ORDER BY last_seen DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.Nickname, &m.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MemberNick — ник в исходном написании (для ЛС); ok=false, если человек не бывал на сервере.
func (s *Store) MemberNick(ctx context.Context, nick string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT nick FROM members WHERE nick_key=?`, strings.ToLower(nick)).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// ---------- права ролей ----------

func joinPerms(p []string) string { return strings.Join(p, ",") }

func splitPerms(v string) []string {
	out := []string{}
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (s *Store) SetRolePerms(ctx context.Context, id int64, perms []string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE roles SET perms=? WHERE id=?`, joinPerms(perms), id)
	return err
}

// PermsOf — права роли, назначенной нику.
func (s *Store) PermsOf(ctx context.Context, nick string) ([]string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT r.perms FROM user_roles u JOIN roles r ON r.id=u.role_id WHERE u.nick=?`,
		strings.ToLower(nick)).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return splitPerms(v), err
}

// ---------- личные сообщения ----------

type DM struct {
	ID     int64  `json:"id"`
	Peer   string `json:"peer"`
	LastID int64  `json:"lastId"`
}

// OpenDM находит или создаёт личный канал двух людей (ники в нижнем регистре).
func (s *Store) OpenDM(ctx context.Context, a, b string) (int64, error) {
	a, b = strings.ToLower(a), strings.ToLower(b)
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT x.channel_id FROM dm_members x JOIN dm_members y ON y.channel_id=x.channel_id
		WHERE x.nick=? AND y.nick=? LIMIT 1`, a, b).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO channels(kind,name,position,created_at) VALUES('dm','',0,?)`, nowMs())
	if err != nil {
		return 0, err
	}
	id, _ = res.LastInsertId()
	for _, n := range []string{a, b} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO dm_members(channel_id,nick) VALUES(?,?)`, id, n); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// DMsOf — личные каналы ника: собеседник и id последнего сообщения (свежие сначала).
func (s *Store) DMsOf(ctx context.Context, nick string) ([]DM, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT d.channel_id, COALESCE(m.nick, o.nick),
			COALESCE((SELECT MAX(id) FROM messages WHERE channel_id=d.channel_id), 0) AS last
		FROM dm_members d
		JOIN dm_members o ON o.channel_id=d.channel_id AND o.nick<>d.nick
		LEFT JOIN members m ON m.nick_key=o.nick
		WHERE d.nick=? ORDER BY last DESC, d.channel_id DESC`, strings.ToLower(nick))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DM{}
	for rows.Next() {
		var d DM
		if err := rows.Scan(&d.ID, &d.Peer, &d.LastID); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DMMembers — участники личного канала (ники в нижнем регистре); пусто — канал не личный.
func (s *Store) DMMembers(ctx context.Context, channelID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT nick FROM dm_members WHERE channel_id=?`, channelID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ArchiveInvites keeps the account bindings, including those from older clients.
func (s *Store) ArchiveInvites(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE invites SET archived=1 WHERE archived=0 AND
 (expires_at<=? OR (max_uses>0 AND max_uses<=(SELECT COUNT(*) FROM invite_clients WHERE code=invites.code)))`, nowMs())
	return err
}

func (s *Store) Retired(ctx context.Context, nick string) (bool, error) {
	var retired bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM retired_nicks WHERE nick_key=?)`, strings.ToLower(nick)).Scan(&retired)
	return retired, err
}

// DeleteMember reserves the name because old messages and DMs identify accounts by nick.
func (s *Store) DeleteMember(ctx context.Context, nick string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	key := strings.ToLower(nick)
	res, err := tx.ExecContext(ctx, `INSERT INTO retired_nicks SELECT nick_key FROM members WHERE nick_key=?`, key)
	if err != nil {
		return err
	}
	if count, err := res.RowsAffected(); err != nil || count != 1 {
		return ErrNotFound
	}
	for _, query := range []string{
		"DELETE FROM accounts WHERE nick_key=?",
		"DELETE FROM members WHERE nick_key=?",
		"DELETE FROM member_admissions WHERE nick_key=?",
		"DELETE FROM device_access WHERE nick_key=?",
		"DELETE FROM user_roles WHERE nick=?",
		"DELETE FROM avatars WHERE nick=?",
		"DELETE FROM ai_memory WHERE nick_key=?",
		"DELETE FROM voice_sessions WHERE nick_key=?",
		"DELETE FROM bans WHERE nick=?",
	} {
		if _, err = tx.ExecContext(ctx, query, key); err != nil {
			return err
		}
	}
	return tx.Commit()
}
