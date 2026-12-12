// Package store — постоянное хранилище на SQLite (каналы, сообщения, реакции, настройки).
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrForbidden = errors.New("forbidden")
)

type Channel struct {
	ID           int64         `json:"id"`
	Kind         string        `json:"kind"` // "text" | "voice"
	Name         string        `json:"name"`
	Position     int           `json:"position"`
	Access       *ChannelRules `json:"access,omitempty"`
	FolderID     int64         `json:"folderId,omitempty"`
	FolderAccess *ChannelRules `json:"-"`
	VoiceLimit   int           `json:"voiceLimit,omitempty"`
}

type Attachment struct {
	URL    string `json:"url"`
	Name   string `json:"name"`
	Mime   string `json:"mime"`
	Size   int64  `json:"size"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type ReplyRef struct {
	ID     int64  `json:"id"`
	Author string `json:"author"`
	Text   string `json:"text"`
}

type Message struct {
	ID          int64               `json:"id"`
	ChannelID   int64               `json:"channelId"`
	Author      string              `json:"author"`
	Text        string              `json:"text"`
	CreatedAt   int64               `json:"createdAt"` // unix ms
	EditedAt    *int64              `json:"editedAt"`
	ReplyTo     *ReplyRef           `json:"replyTo"`
	Attachments []Attachment        `json:"attachments"`
	Reactions   map[string][]string `json:"reactions"`
	Pinned      *Pin                `json:"pinned,omitempty"`
	Embeds      []Embed             `json:"embeds,omitempty"`
	Poll        *Poll               `json:"poll,omitempty"`
	VoiceInvite int64               `json:"voiceInvite,omitempty"`
}

type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS settings(
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS channels(
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	kind       TEXT NOT NULL,
	name       TEXT NOT NULL,
	position   INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages(
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	channel_id  INTEGER NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
	author      TEXT NOT NULL,
	text        TEXT NOT NULL DEFAULT '',
	reply_to    INTEGER,
	attachments TEXT NOT NULL DEFAULT '[]',
	created_at  INTEGER NOT NULL,
	edited_at   INTEGER
);
CREATE INDEX IF NOT EXISTS messages_channel ON messages(channel_id, id);
CREATE TABLE IF NOT EXISTS invites(
	code         TEXT PRIMARY KEY,
	label        TEXT NOT NULL DEFAULT '',
	created_by   TEXT NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	uses         INTEGER NOT NULL DEFAULT 0,
	last_used_at INTEGER
);
CREATE TABLE IF NOT EXISTS roles(
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	name     TEXT NOT NULL,
	color    TEXT NOT NULL DEFAULT '#99aab5',
	position INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS user_roles(
	nick    TEXT PRIMARY KEY, -- ник в нижнем регистре; одна роль на человека
	role_id INTEGER NOT NULL REFERENCES roles(id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS avatars(
	nick       TEXT PRIMARY KEY, -- ник в нижнем регистре
	url        TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS reactions(
	message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
	emoji      TEXT NOT NULL,
	author     TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY(message_id, emoji, author)
);
`

func Open(dataDir string) (*Store, error) {
	path := filepath.Join(dataDir, "z228.db")
	dsn := "file:" + filepath.ToSlash(path) +
		"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Один писатель — никаких SQLITE_BUSY; для чата на десятки человек этого с запасом.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := s.seed(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Snapshot пишет целостную копию базы в path (VACUUM INTO) — на ходу, без остановки сервера.
func (s *Store) Snapshot(ctx context.Context, path string) error {
	_ = os.Remove(path)
	_, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}

func (s *Store) seed(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channels`).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	for _, ch := range []struct{ kind, name string }{
		{"text", "пишущая залупа"},
		{"text", "фото залупы"},
		{"voice", "говорящая залупа"},
		{"voice", "шепчущая залупа"},
		{"voice", "молчащая залупа"},
	} {
		if _, err := s.CreateChannel(ctx, ch.kind, ch.name); err != nil {
			return err
		}
	}
	return nil
}

// ---------- settings ----------

func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// ---------- invites (ключи доступа) ----------

type Invite struct {
	Code       string `json:"code"`
	Label      string `json:"label"`
	CreatedBy  string `json:"createdBy"`
	CreatedAt  int64  `json:"createdAt"`
	Uses       int    `json:"uses"`
	LastUsedAt *int64 `json:"lastUsedAt"`
	MaxUses    int    `json:"maxUses"`   // 0 — без ограничения, 1 — разовый
	ExpiresAt  *int64 `json:"expiresAt"` // nil — бессрочный
	People     int    `json:"people"`    // сколько разных людей вошли по ключу
}

func (s *Store) Invites(ctx context.Context) ([]Invite, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT code, label, created_by, created_at, uses, last_used_at, max_uses, expires_at,
		(SELECT COUNT(*) FROM invite_clients c WHERE c.code=invites.code) FROM invites WHERE archived=0 ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invite{}
	for rows.Next() {
		var in Invite
		var last, exp sql.NullInt64
		if err := rows.Scan(&in.Code, &in.Label, &in.CreatedBy, &in.CreatedAt, &in.Uses, &last, &in.MaxUses, &exp, &in.People); err != nil {
			return nil, err
		}
		if last.Valid {
			v := last.Int64
			in.LastUsedAt = &v
		}
		if exp.Valid {
			v := exp.Int64
			in.ExpiresAt = &v
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

func (s *Store) InviteRequired(ctx context.Context) (bool, error) {
	var required bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM settings WHERE key='invite_required')
		OR EXISTS(SELECT 1 FROM invites)`).Scan(&required)
	return required, err
}

// CreateInvite: maxUses — сколько разных людей могут войти (0 — сколько угодно), expiresAt — срок (0 — бессрочно).
func (s *Store) CreateInvite(ctx context.Context, code, label, by string, maxUses int, expiresAt int64) error {
	var exp any
	if expiresAt > 0 {
		exp = expiresAt
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO invites(code,label,created_by,created_at,max_uses,expires_at) VALUES(?,?,?,?,?,?)`, code, label, by, nowMs(), maxUses, exp); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO settings(key,value) VALUES('invite_required','1')`); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) DeleteInvite(ctx context.Context, code string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM invites WHERE code=?`, code)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- roles ----------

type Role struct {
	ID              int64            `json:"id"`
	Name            string           `json:"name"`
	Color           string           `json:"color"`
	Position        int              `json:"position"`
	Perms           []string         `json:"perms"`
	LabelVisibility *LabelVisibility `json:"-"`
}

// Roles — роли по порядку и кому какая назначена (ник в нижнем регистре -> id роли).
func (s *Store) Roles(ctx context.Context) ([]Role, map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, color, position, perms, label_visibility FROM roles ORDER BY position, id`)
	if err != nil {
		return nil, nil, err
	}
	roles := []Role{}
	for rows.Next() {
		var r Role
		var perms, visibility string
		if err := rows.Scan(&r.ID, &r.Name, &r.Color, &r.Position, &perms, &visibility); err != nil {
			rows.Close()
			return nil, nil, err
		}
		r.Perms = splitPerms(perms)
		if visibility != "" {
			r.LabelVisibility = &LabelVisibility{}
			if err := json.Unmarshal([]byte(visibility), r.LabelVisibility); err != nil {
				rows.Close()
				return nil, nil, err
			}
		}
		roles = append(roles, r)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT nick, role_id FROM user_roles`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	assigned := map[string]int64{}
	for rows.Next() {
		var nick string
		var id int64
		if err := rows.Scan(&nick, &id); err != nil {
			return nil, nil, err
		}
		assigned[nick] = id
	}
	return roles, assigned, rows.Err()
}

func (s *Store) CreateRole(ctx context.Context, name, color string, perms []string) error {
	var pos int
	_ = s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(position),0)+1 FROM roles`).Scan(&pos)
	_, err := s.db.ExecContext(ctx, `INSERT INTO roles(name,color,position,perms) VALUES(?,?,?,?)`, name, color, pos, joinPerms(perms))
	return err
}

func (s *Store) DeleteRole(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM roles WHERE id=?`, id)
	return err
}

// MoveRole сдвигает роль выше (dir<0) или ниже (dir>0) — от порядка зависит порядок групп справа.
func (s *Store) MoveRole(ctx context.Context, id int64, dir int) error {
	roles, _, err := s.Roles(ctx)
	if err != nil {
		return err
	}
	idx := -1
	for i, r := range roles {
		if r.ID == id {
			idx = i
		}
	}
	j := idx + dir
	if idx < 0 || j < 0 || j >= len(roles) {
		return nil
	}
	roles[idx], roles[j] = roles[j], roles[idx]
	for i, r := range roles {
		if _, err := s.db.ExecContext(ctx, `UPDATE roles SET position=? WHERE id=?`, i, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// AssignRole назначает нику роль; roleID=0 — снять.
func (s *Store) AssignRole(ctx context.Context, nick string, roleID int64) error {
	nick = strings.ToLower(nick)
	if roleID == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM user_roles WHERE nick=?`, nick)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_roles(nick,role_id) VALUES(?,?) ON CONFLICT(nick) DO UPDATE SET role_id=excluded.role_id`, nick, roleID)
	return err
}

// ---------- avatars ----------

// Avatars — все аватарки: ник в нижнем регистре -> URL картинки.
func (s *Store) Avatars(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT nick, url FROM avatars`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var nick, url string
		if err := rows.Scan(&nick, &url); err != nil {
			return nil, err
		}
		out[nick] = url
	}
	return out, rows.Err()
}

// SetAvatar ставит аватарку нику; пустой url — убрать.
func (s *Store) SetAvatar(ctx context.Context, nick, url string) error {
	nick = strings.ToLower(nick)
	if url == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM avatars WHERE nick=?`, nick)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO avatars(nick,url,updated_at) VALUES(?,?,?) ON CONFLICT(nick) DO UPDATE SET url=excluded.url, updated_at=excluded.updated_at`,
		nick, url, nowMs())
	return err
}

// ---------- channels ----------

func (s *Store) Channels(ctx context.Context) ([]Channel, error) {
	// личные каналы (kind='dm') в общий список не попадают
	return s.listChannels(ctx, `WHERE c.kind IN ('text','voice') ORDER BY c.kind DESC, c.position, c.id`)
}

func (s *Store) Folders(ctx context.Context) ([]Channel, error) {
	return s.listChannels(ctx, `WHERE c.kind='folder' ORDER BY c.position, c.id`)
}

const channelSelect = `SELECT c.id,c.kind,c.name,c.position,c.access,COALESCE(c.folder_id,0),COALESCE(f.access,''),c.voice_limit
 FROM channels c LEFT JOIN channels f ON f.id=c.folder_id `

func (s *Store) listChannels(ctx context.Context, suffix string) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, channelSelect+suffix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Channel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Channel(ctx context.Context, id int64) (Channel, error) {
	c, err := scanChannel(s.db.QueryRowContext(ctx, channelSelect+`WHERE c.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

func (s *Store) CreateChannel(ctx context.Context, kind, name string) (Channel, error) {
	return s.CreateChannelInFolder(ctx, kind, name, 0)
}

func (s *Store) CreateChannelInFolder(ctx context.Context, kind, name string, folderID int64) (Channel, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO channels(kind,name,position,created_at,folder_id)
		SELECT ?,?,COALESCE((SELECT MAX(position) FROM channels WHERE kind=? AND COALESCE(folder_id,0)=?),0)+1,?,NULLIF(?,0)
		WHERE ?=0 OR EXISTS(SELECT 1 FROM channels WHERE id=? AND kind='folder')`,
		kind, name, kind, folderID, nowMs(), folderID, folderID, folderID)
	if err != nil {
		return Channel{}, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return Channel{}, err
	} else if n == 0 {
		return Channel{}, ErrNotFound
	}
	id, _ := res.LastInsertId()
	return s.Channel(ctx, id)
}

func (s *Store) RenameChannel(ctx context.Context, id int64, name string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE channels SET name=? WHERE id=?`, name, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteChannel(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM channels WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MoveChannel сдвигает канал на одну позицию вверх (dir<0) или вниз (dir>0) внутри папки и своего типа.
func (s *Store) MoveChannel(ctx context.Context, id int64, dir int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT c.id
		FROM channels c JOIN channels target ON target.id=?
		WHERE target.kind IN ('text','voice') AND c.kind=target.kind AND c.folder_id IS target.folder_id
		ORDER BY c.position, c.id`, id)
	if err != nil {
		return err
	}
	var ids []int64
	idx := -1
	for rows.Next() {
		var channelID int64
		if err := rows.Scan(&channelID); err != nil {
			rows.Close()
			return err
		}
		if channelID == id {
			idx = len(ids)
		}
		ids = append(ids, channelID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	j := idx + dir
	if idx < 0 || j < 0 || j >= len(ids) || j == idx {
		return nil
	}
	ids[idx], ids[j] = ids[j], ids[idx]
	for position, channelID := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE channels SET position=? WHERE id=?`, position, channelID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---------- messages ----------

const msgSelect = `
SELECT m.id, m.channel_id, m.author, m.text, m.attachments, m.created_at, m.edited_at,
       r.id, r.author, r.text, m.pinned_at, m.pinned_by, m.embeds, m.poll, m.voice_invite
FROM messages m
LEFT JOIN messages r ON r.id = m.reply_to AND r.channel_id = m.channel_id
`

func scanMessage(sc interface{ Scan(...any) error }) (Message, error) {
	var m Message
	var att string
	var edited sql.NullInt64
	var rID sql.NullInt64
	var rAuthor, rText sql.NullString
	var pinnedAt sql.NullInt64
	var pinnedBy, embeds, poll string
	if err := sc.Scan(&m.ID, &m.ChannelID, &m.Author, &m.Text, &att, &m.CreatedAt, &edited, &rID, &rAuthor, &rText,
		&pinnedAt, &pinnedBy, &embeds, &poll, &m.VoiceInvite); err != nil {
		return m, err
	}
	if pinnedAt.Valid {
		m.Pinned = &Pin{By: pinnedBy, At: pinnedAt.Int64}
	}
	if embeds != "" && embeds != "[]" {
		_ = json.Unmarshal([]byte(embeds), &m.Embeds)
	}
	m.Poll = parsePoll(poll)
	if edited.Valid {
		v := edited.Int64
		m.EditedAt = &v
	}
	if rID.Valid {
		txt := rText.String
		if r := []rune(txt); len(r) > 120 {
			txt = string(r[:120]) + "…"
		}
		m.ReplyTo = &ReplyRef{ID: rID.Int64, Author: rAuthor.String, Text: txt}
	}
	m.Attachments = []Attachment{}
	_ = json.Unmarshal([]byte(att), &m.Attachments)
	m.Reactions = map[string][]string{}
	return m, nil
}

// History возвращает до limit сообщений канала с id < before (before=0 — самые свежие), в хронологическом порядке.
func (s *Store) History(ctx context.Context, channelID, before int64, limit int) ([]Message, bool, error) {
	q := msgSelect + `WHERE m.channel_id=? AND (?=0 OR m.id<?) ORDER BY m.id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, q, channelID, before, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			rows.Close()
			return nil, false, err
		}
		out = append(out, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if err := s.fillReactions(ctx, out); err != nil {
		return nil, false, err
	}
	if out == nil {
		out = []Message{}
	}
	return out, hasMore, nil
}

func (s *Store) fillReactions(ctx context.Context, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	idx := make(map[int64]int, len(msgs))
	args := make([]any, 0, len(msgs))
	for i, m := range msgs {
		idx[m.ID] = i
		args = append(args, m.ID)
	}
	q := `SELECT message_id, emoji, author FROM reactions WHERE message_id IN (?` +
		strings.Repeat(",?", len(args)-1) + `) ORDER BY created_at`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var emoji, author string
		if err := rows.Scan(&id, &emoji, &author); err != nil {
			return err
		}
		m := &msgs[idx[id]]
		m.Reactions[emoji] = append(m.Reactions[emoji], author)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return s.fillPolls(ctx, msgs)
}

func (s *Store) Message(ctx context.Context, id int64) (Message, error) {
	m, err := scanMessage(s.db.QueryRowContext(ctx, msgSelect+`WHERE m.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	one := []Message{m}
	if err := s.fillReactions(ctx, one); err != nil {
		return m, err
	}
	return one[0], nil
}

func (s *Store) CreateMessage(ctx context.Context, channelID int64, author, text string, replyTo int64, atts []Attachment) (Message, error) {
	if atts == nil {
		atts = []Attachment{}
	}
	attJSON, _ := json.Marshal(atts)
	var reply any
	if replyTo > 0 {
		var ch int64
		if err := s.db.QueryRowContext(ctx, `SELECT channel_id FROM messages WHERE id=?`, replyTo).Scan(&ch); err == nil && ch == channelID {
			reply = replyTo
		}
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO messages(channel_id,author,text,reply_to,attachments,created_at) VALUES(?,?,?,?,?,?)`,
		channelID, author, text, reply, string(attJSON), nowMs())
	if err != nil {
		return Message{}, err
	}
	id, _ := res.LastInsertId()
	return s.Message(ctx, id)
}

func (s *Store) CreateVoiceInvite(ctx context.Context, dm, room int64, author string) (Message, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO messages(channel_id,author,text,voice_invite,created_at) VALUES(?,?,?,?,?)`,
		dm, author, "Приглашение в голосовой канал", room, nowMs())
	if err != nil {
		return Message{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Message{}, err
	}
	return s.Message(ctx, id)
}

// EditMessage меняет текст; править может только автор.
func (s *Store) EditMessage(ctx context.Context, id int64, author, text string) (Message, error) {
	m, err := s.Message(ctx, id)
	if err != nil {
		return m, err
	}
	if m.Author != author || m.VoiceInvite != 0 {
		return m, ErrForbidden
	}
	if strings.TrimSpace(text) == "" && len(m.Attachments) == 0 {
		return m, errors.New("empty")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE messages SET text=?, edited_at=?, embeds='[]' WHERE id=?`, text, nowMs(), id); err != nil {
		return m, err
	}
	return s.Message(ctx, id)
}

// DeleteMessage удаляет сообщение; может автор или админ (force).
func (s *Store) DeleteMessage(ctx context.Context, id int64, author string, force bool) (Message, error) {
	m, err := s.Message(ctx, id)
	if err != nil {
		return m, err
	}
	if !force && m.Author != author {
		return m, ErrForbidden
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, id)
	return m, err
}

// ToggleReaction добавляет/убирает реакцию и возвращает обновлённое сообщение.
func (s *Store) ToggleReaction(ctx context.Context, id int64, emoji, author string) (Message, error) {
	if _, err := s.Message(ctx, id); err != nil {
		return Message{}, err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM reactions WHERE message_id=? AND emoji=? AND author=?`, id, emoji, author)
	if err != nil {
		return Message{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO reactions(message_id,emoji,author,created_at) VALUES(?,?,?,?)`, id, emoji, author, nowMs()); err != nil {
			return Message{}, err
		}
	}
	return s.Message(ctx, id)
}

func nowMs() int64 { return time.Now().UnixMilli() }
