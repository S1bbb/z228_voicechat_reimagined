package store

// Дополнительные запросы адаптера. Существующая схема и методы чата не меняются.
import "context"

func (s *Store) MattermostHistory(ctx context.Context, channel, before, after, since int64, offset, limit int) ([]Message, bool, error) {
	q := msgSelect + `WHERE m.channel_id=? AND (?=0 OR m.id<?) AND (?=0 OR m.id>?)
		AND (?=0 OR m.created_at>? OR m.edited_at>?) ORDER BY m.id DESC LIMIT ? OFFSET ?`
	return s.mattermostMessages(ctx, q, limit, channel, before, before, after, after, since, since, since, limit+1, offset)
}

func (s *Store) MattermostThread(ctx context.Context, channel, root int64) ([]Message, bool, error) {
	q := `WITH RECURSIVE replies(id) AS (SELECT ? UNION SELECT m.id FROM messages m JOIN replies r ON m.reply_to=r.id WHERE m.channel_id=?) ` +
		msgSelect + `WHERE m.channel_id=? AND m.id IN (SELECT id FROM replies) ORDER BY m.id DESC LIMIT ?`
	return s.mattermostMessages(ctx, q, 200, root, channel, channel, 201)
}

func (s *Store) mattermostMessages(ctx context.Context, q string, limit int, args ...any) ([]Message, bool, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	out := []Message{}
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			rows.Close()
			return nil, false, err
		}
		out = append(out, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, false, err
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if err := s.fillReactions(ctx, out); err != nil {
		return nil, false, err
	}
	return out, more, nil
}

func (s *Store) MattermostChannelStats(ctx context.Context, channel int64) (count, last int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(created_at),0) FROM messages WHERE channel_id=?`, channel).Scan(&count, &last)
	return
}

func (s *Store) MattermostReplyCount(ctx context.Context, message int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE reply_to=?`, message).Scan(&n)
	return n, err
}

func (s *Store) MattermostReadCount(ctx context.Context, channel, viewed int64) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE channel_id=? AND created_at<=?`, channel, viewed).Scan(&n)
	return n, err
}
