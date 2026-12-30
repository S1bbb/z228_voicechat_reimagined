package store

import (
	"context"
	"testing"
	"time"
)

func TestYearRecap(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	base := time.Date(2026, 1, 1, 23, 30, 0, 0, recapZone)
	const minute int64 = 60000
	sql := func(q string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	sql("INSERT INTO bans(nick,created_at) VALUES('бан',0)")
	sql("INSERT INTO channels(id,kind,name,position,created_at,access,folder_id) VALUES(20,'folder','private',0,0,'hidden',NULL),(21,'voice','private',0,0,'',20),(22,'text','private',0,0,'',20),(23,'dm','dm',0,0,'',NULL),(24,'voice','hidden',0,0,'hidden',NULL)")
	add := func(name string, room, from, to int64) {
		id, err := s.VoiceStart(ctx, name, room, "test", base.UnixMilli()+from*minute)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.VoiceEnd(ctx, id, base.UnixMilli()+to*minute); err != nil {
			t.Fatal(err)
		}
	}
	add("Тест", 3, 0, 60)
	add("теСТ", 3, 1, 3)
	add("Two", 3, 15, 45)
	add("Three", 3, 30, 40)
	add("Бан", 3, 0, 90)
	add("Hidden", 21, 0, 90)
	add("Тест", 24, 0, 90)
	add("А", 4, 15, 80)
	add("Б", 4, 30, 90)
	add("Тест", 4, 35, 39)
	// Одновременные пересечения одного дуэта в двух комнатах.
	add("Two", 4, 36, 37)
	for _, m := range []struct {
		ch   int
		name string
	}{{1, "ТЕСТ"}, {1, "AI"}, {1, "БАН"}, {22, "Тест"}, {23, "Тест"}} {
		sql(`INSERT INTO messages(channel_id,author,created_at,attachments) VALUES(?,?,?,'[{"mime":"image/png"},{"mime":"video/mp4"}]')`, m.ch, m.name, base.UnixMilli())
	}
	sql("INSERT INTO messages(channel_id,author,created_at) VALUES(1,'Two',?)", base.UnixMilli())
	r, err := s.YearRecap(ctx, "Тест", base.Add(70*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	u, g := r.Me, r.Server
	if u.Total != 60*minute || u.Night != u.Total || u.Days != 2 || u.Joins != 3 || u.RoomTime != u.Total || u.Best != u.Total || u.People != 4 || len(u.Friends) != 3 || u.Friends[0].Name != "Two" || u.Friends[0].Time != 30*minute {
		t.Fatalf("user: %+v", u)
	}
	if g.Together != 55*minute || g.Longest != 40*minute || g.Peak != 4 || g.PeakTime != minute || g.Total != 195*minute || g.Users != 5 || g.Hours[23] != 60*minute || g.Hours[0] != 135*minute {
		t.Fatalf("server: %+v", g)
	}
	if u.Messages != 1 || u.Files != 2 || g.Messages != 2 || g.Authors != 2 || g.Images != 1 || g.Video != 1 {
		t.Fatalf("chat: %+v %+v", u, g)
	}
}

func TestRecapYearBoundaries(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, recapZone)
	end := start.AddDate(1, 0, 0)
	for _, at := range []time.Time{start, end} {
		id, err := s.VoiceStart(ctx, "User", 3, "Public", at.UnixMilli()-10000)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.VoiceEnd(ctx, id, at.UnixMilli()+10000); err != nil {
			t.Fatal(err)
		}
	}
	r, err := s.YearRecap(ctx, "USER", end.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if r.AsOf != end.UnixMilli() || r.Me.Total != 20000 || r.Me.Best != 10000 || r.Me.Days != 2 || r.Server.Together != 0 || r.Me.Night != 20000 {
		t.Fatalf("boundary: %+v", r.Me)
	}
}
