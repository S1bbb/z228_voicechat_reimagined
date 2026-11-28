package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

const schemaChannelFeatures = `
CREATE TABLE IF NOT EXISTS attachment_channels(
	url TEXT NOT NULL,
	channel_id INTEGER NOT NULL,
	uploader TEXT NOT NULL DEFAULT '',
	PRIMARY KEY(url, channel_id)
);
CREATE TABLE IF NOT EXISTS gitlab_deliveries(
	id TEXT PRIMARY KEY,
	received_at INTEGER NOT NULL
);
`

type ChannelRules struct {
	Roles   []int64  `json:"roles"`
	Members []string `json:"members"`
}

func scanChannel(row interface{ Scan(...any) error }) (Channel, error) {
	var c Channel
	var access, inherited string
	if err := row.Scan(&c.ID, &c.Kind, &c.Name, &c.Position, &access, &c.FolderID, &inherited); err != nil {
		return c, err
	}
	if inherited != "" {
		c.FolderAccess = &ChannelRules{}
		if err := json.Unmarshal([]byte(inherited), c.FolderAccess); err != nil {
			return c, err
		}
	}
	if access != "" {
		c.Access = &ChannelRules{}
		if err := json.Unmarshal([]byte(access), c.Access); err != nil {
			return c, err
		}
	}
	return c, nil
}

func (s *Store) SetChannelRules(ctx context.Context, id int64, rules *ChannelRules) error {
	access := ""
	if rules != nil {
		b, err := json.Marshal(rules)
		if err != nil {
			return err
		}
		access = string(b)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE channels SET access=? WHERE id=? AND kind IN ('text','voice','folder')`, access, id)
	if err == nil {
		if count, _ := res.RowsAffected(); count == 0 {
			return ErrNotFound
		}
	}
	return err
}

func (s *Store) SetChannelFolder(ctx context.Context, channelID, folderID int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE channels SET folder_id=NULLIF(?,0) WHERE id=? AND kind IN ('text','voice')
	AND (?=0 OR EXISTS(SELECT 1 FROM channels WHERE id=? AND kind='folder'))`, folderID, channelID, folderID, folderID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteEmptyFolder(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM channels WHERE id=? AND kind='folder'
	AND NOT EXISTS(SELECT 1 FROM channels WHERE folder_id=?)`, id, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrForbidden
	}
	return nil
}

func (s *Store) ChannelRole(ctx context.Context, nick string) (id int64, perms []string, err error) {
	var raw string
	err = s.db.QueryRowContext(ctx, `SELECT r.id,r.perms FROM roles r JOIN user_roles u ON u.role_id=r.id WHERE u.nick=?`, strings.ToLower(nick)).Scan(&id, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil, nil
	}
	return id, splitPerms(raw), err
}

func (s *Store) BindAttachment(ctx context.Context, url string, room int64, uploader string) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO attachment_channels(url,channel_id,uploader) SELECT ?,?,?
		WHERE NOT EXISTS (SELECT 1 FROM attachment_channels WHERE url=?)`, url, room, uploader, url)
	if err == nil {
		if count, _ := res.RowsAffected(); count == 0 {
			return ErrForbidden
		}
	}
	return err
}

type AttachmentBinding struct {
	ChannelID int64
	Uploader  string
}

func (s *Store) AttachmentBindings(ctx context.Context, url string) ([]AttachmentBinding, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT channel_id,uploader FROM attachment_channels WHERE url=?`, url)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AttachmentBinding
	for rows.Next() {
		var item AttachmentBinding
		if err := rows.Scan(&item.ChannelID, &item.Uploader); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) CreateVoiceInvite(ctx context.Context, dm, room int64, author string) (Message, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO messages(channel_id,author,voice_invite,created_at) VALUES(?,?,?,?)`, dm, author, room, nowMs())
	if err != nil {
		return Message{}, err
	}
	id, _ := res.LastInsertId()
	return s.Message(ctx, id)
}

func (s *Store) RecordGitLab(ctx context.Context, event string, room int64, text string) (Message, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Message{}, false, err
	}
	defer tx.Rollback()
	now := nowMs()
	if _, err := tx.ExecContext(ctx, `DELETE FROM gitlab_deliveries WHERE received_at<?`, now-7*24*60*60*1000); err != nil {
		return Message{}, false, err
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO gitlab_deliveries(id,received_at) VALUES(?,?)`, event, now)
	if err != nil {
		return Message{}, false, err
	}
	if count, _ := res.RowsAffected(); count == 0 {
		return Message{}, false, nil
	}
	res, err = tx.ExecContext(ctx, `INSERT INTO messages(channel_id,author,text,created_at,source) VALUES(?,?,?,?,?)`, room, "GitLab", text, now, "gitlab")
	if err != nil {
		return Message{}, false, err
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		return Message{}, false, err
	}
	msg, err := s.Message(ctx, id)
	return msg, err == nil, err
}

type LabelVisibility struct {
	RoleID     int64   `json:"roleId"`
	ChannelIDs []int64 `json:"channelIds"`
}

func (s *Store) SetLabelVisibility(ctx context.Context, id int64, rule *LabelVisibility) error {
	value := ""
	if rule != nil {
		raw, err := json.Marshal(rule)
		if err != nil {
			return err
		}
		value = string(raw)
	}
	res, err := s.db.ExecContext(ctx, "UPDATE roles SET label_visibility=? WHERE id=?", value, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
