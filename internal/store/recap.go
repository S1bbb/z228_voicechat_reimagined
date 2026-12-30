package store

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
)

// Голос и история сообщений привязаны к нику, как в VoiceStats.
// Наружу уходят только общие показатели и итоги запрашивающего пользователя.
type Recap struct {
	AsOf   int64       `json:"asOf"`
	Server RecapServer `json:"server"`
	Me     *RecapUser  `json:"me,omitempty"`
}

type RecapServer struct {
	FirstVoice int64     `json:"firstVoice"`
	Together   int64     `json:"together"`
	Total      int64     `json:"total"`
	Company    int64     `json:"company"`
	Joins      int       `json:"joins"`
	Users      int       `json:"users"`
	Hours      [24]int64 `json:"hours"`
	Days       []bool    `json:"days"`
	Longest    int64     `json:"longest"`
	Start      int64     `json:"start"`
	Peak       int       `json:"peak"`
	PeakAt     int64     `json:"peakAt"`
	PeakRoom   string    `json:"peakRoom"`
	PeakTime   int64     `json:"peakTime"`
	Authors    int       `json:"authors"`
	Messages   int       `json:"messages"`
	Images     int       `json:"images"`
	Video      int       `json:"video"`
	Audio      int       `json:"audio"`
	Other      int       `json:"other"`
}
type RecapUser struct {
	Name     string        `json:"name"`
	Total    int64         `json:"total"`
	Joins    int           `json:"joins"`
	Best     int64         `json:"best"`
	Night    int64         `json:"night"`
	Days     int           `json:"days"`
	Room     string        `json:"room"`
	RoomTime int64         `json:"roomTime"`
	People   int           `json:"people"`
	Friends  []RecapFriend `json:"friends"`
	Messages int           `json:"messages"`
	Files    int           `json:"files"`
}
type RecapFriend struct {
	Name string `json:"name"`
	Time int64  `json:"time"`
}

const publicRecapChannel = ` ch.access='' AND (ch.folder_id IS NULL OR EXISTS (
 SELECT 1 FROM channels f WHERE f.id=ch.folder_id AND f.kind='folder' AND f.access='')) `

type recapEvent struct {
	at, room int64
	key      string
	delta    int
}

var recapZone = time.FixedZone("MSK", 3*3600)

func (s *Store) YearRecap(ctx context.Context, nick string, now time.Time) (Recap, error) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, recapZone)
	cutoff := min(now.UnixMilli(), from.AddDate(1, 0, 0).UnixMilli())
	result := Recap{AsOf: cutoff}
	if nick != "" {
		result.Me = &RecapUser{Name: nick}
	}
	if cutoff <= from.UnixMilli() {
		return result, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Recap{}, err
	}
	defer tx.Rollback()
	banned := map[string]bool{}
	bans, err := tx.QueryContext(ctx, "SELECT nick FROM bans")
	if err != nil {
		return Recap{}, err
	}
	defer bans.Close()
	for bans.Next() {
		var name string
		if err = bans.Scan(&name); err != nil {
			return Recap{}, err
		}
		banned[strings.ToLower(name)] = true
	}
	if err = bans.Err(); err != nil {
		return Recap{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT v.nick_key,v.nick,ch.id,ch.name,v.started_at,v.ended_at
 FROM voice_sessions v JOIN channels ch ON ch.id=v.channel_id
 WHERE ch.kind='voice' AND `+publicRecapChannel+` AND v.ended_at>? AND v.started_at<? AND v.ended_at-v.started_at>=?
 ORDER BY v.started_at,v.id`, from.UnixMilli(), cutoff, voiceMinMs)
	if err != nil {
		return Recap{}, err
	}
	defer rows.Close()
	var events []recapEvent
	names, rooms := map[string]string{}, map[int64]string{}
	me := strings.ToLower(nick)
	for rows.Next() {
		var key, name, roomName string
		var room, start, end int64
		if err = rows.Scan(&key, &name, &room, &roomName, &start, &end); err != nil {
			return Recap{}, err
		}
		start, end = max(start, from.UnixMilli()), min(end, cutoff)
		if banned[key] || key == "" || end <= start {
			continue
		}
		names[key], rooms[room] = name, roomName
		events = append(events, recapEvent{start, room, key, 1}, recapEvent{end, room, key, -1})
		result.Server.Joins++
		if me == key {
			result.Me.Joins++
			result.Me.Best = max(result.Me.Best, end-start)
		}
	}
	if err = rows.Err(); err != nil {
		return Recap{}, err
	}
	// Не читаем текст сообщения, имена файлов и ссылки на вложения.
	messages, err := tx.QueryContext(ctx, `SELECT m.author, j.key, json_extract(j.value,'$.mime')
 FROM messages m JOIN channels ch ON ch.id=m.channel_id
 LEFT JOIN json_each(CASE WHEN json_valid(m.attachments) THEN m.attachments ELSE '[]' END) j
 WHERE ch.kind='text' AND `+publicRecapChannel+` AND m.created_at>=? AND m.created_at<?`, from.UnixMilli(), cutoff)
	if err != nil {
		return Recap{}, err
	}
	defer messages.Close()
	authors := map[string]bool{}
	for messages.Next() {
		var name string
		var index *int
		var mime *string
		if err = messages.Scan(&name, &index, &mime); err != nil {
			return Recap{}, err
		}
		key := strings.ToLower(name)
		if key == "" || key == "ai" || banned[key] {
			continue
		}
		authors[key] = true
		if index == nil || *index == 0 {
			result.Server.Messages++
			if me == key {
				result.Me.Messages++
			}
		}
		if index == nil {
			continue
		}
		if me == key {
			result.Me.Files++
		}
		kind := ""
		if mime != nil {
			kind, _, _ = strings.Cut(strings.ToLower(*mime), "/")
		}
		switch kind {
		case "image":
			result.Server.Images++
		case "video":
			result.Server.Video++
		case "audio":
			result.Server.Audio++
		default:
			result.Server.Other++
		}
	}
	if err = messages.Err(); err != nil {
		return Recap{}, err
	}
	if err = tx.Commit(); err != nil {
		return Recap{}, err
	}
	result.Server.Authors = len(authors)
	result.voice(events, names, rooms, me)
	return result, nil
}

// Разбиваем шкалу времени в точках входа и выхода. Одновременные встречи
// в разных комнатах дают один интервал «вместе», а не сумму длительностей.
func (r *Recap) voice(events []recapEvent, names map[string]string, rooms map[int64]string, me string) {
	if len(events) == 0 {
		return
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].at < events[j].at })
	s, u := &r.Server, r.Me
	s.Users = len(names)
	s.FirstVoice = events[0].at
	const hour int64 = 3600000
	day := func(ms int64) int64 { return (ms + 3*hour) / (24 * hour) }
	first := day(s.FirstVoice)
	s.Days = make([]bool, day(r.AsOf-1)-first+1)
	active := map[int64]map[string]int{}
	since := map[int64]int64{}
	with := map[string]int64{}
	roomTimes := map[int64]int64{}
	myDays := map[int64]bool{}
	for i := 0; i < len(events); {
		t := events[i].at
		// События с одинаковым временем обрабатываются до подсчёта интервала.
		for i < len(events) && events[i].at == t {
			e := events[i]
			if active[e.room] == nil {
				active[e.room] = map[string]int{}
			}
			a := active[e.room]
			a[e.key] += e.delta
			if a[e.key] == 0 {
				delete(a, e.key)
			}
			i++
		}
		if i == len(events) {
			break
		}
		end := events[i].at
		dt := end - t
		// После переподключения предыдущая запись может закончиться
		// позже новой. Один ник за интервал не удваивает время пары.
		present, together := map[string]bool{}, map[string]bool{}
		companions := map[string]bool{}
		for id, a := range active {
			n := len(a)
			if n == 0 {
				delete(active, id)
			}
			for key := range a {
				present[key] = true
				if n >= 2 {
					together[key] = true
				}
			}
			if n >= 2 {
				if since[id] == 0 {
					since[id] = t
				}
				if elapsed := end - since[id]; elapsed > s.Longest {
					s.Longest, s.Start = elapsed, since[id]
				}
				if n > s.Peak || (n == s.Peak && t == s.PeakAt && rooms[id] < s.PeakRoom) {
					s.Peak, s.PeakRoom, s.PeakAt, s.PeakTime = n, rooms[id], t, dt
				} else if n == s.Peak && s.PeakRoom == rooms[id] && t == s.PeakAt+s.PeakTime {
					s.PeakTime += dt
				}
			} else {
				delete(since, id)
			}
			if a[me] > 0 {
				roomTimes[id] += dt
				for other := range a {
					if other != me {
						companions[other] = true
					}
				}
			}
		}
		for key := range companions {
			with[key] += dt
		}
		count, company, here := len(present), len(together), present[me]
		if count == 0 {
			continue
		}
		s.Total += int64(count) * dt
		s.Company += int64(company) * dt
		if company > 0 {
			s.Together += dt
		}
		if here {
			u.Total += dt
		}
		for start := t; start < end; {
			h := (start/hour + 3) % 24
			next := min(end, (start/hour+1)*hour)
			s.Hours[h] += (next - start) * int64(count)
			if company > 0 {
				s.Days[day(start)-first] = true
			}
			if here {
				myDays[day(start)] = true
				if h >= 21 || h < 3 {
					u.Night += next - start
				}
			}
			start = next
		}
	}
	if u == nil {
		return
	}
	u.Days = len(myDays)
	for id, d := range roomTimes {
		if d > u.RoomTime || d == u.RoomTime && rooms[id] < u.Room {
			u.Room, u.RoomTime = rooms[id], d
		}
	}
	u.People = len(with)
	for k, d := range with {
		u.Friends = append(u.Friends, RecapFriend{names[k], d})
	}
	slices.SortFunc(u.Friends, func(a, b RecapFriend) int {
		if a.Time == b.Time {
			return strings.Compare(a.Name, b.Name)
		}
		if a.Time > b.Time {
			return -1
		}
		return 1
	})
	u.Friends = u.Friends[:min(len(u.Friends), 3)]
}
