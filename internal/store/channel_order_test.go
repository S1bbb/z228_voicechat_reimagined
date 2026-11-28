package store

import (
	"context"
	"slices"
	"testing"
)

func TestMoveChannelStaysWithinFolderAndType(t *testing.T) {
	st := open(t)
	ctx := context.Background()
	create := func(kind, name string) int64 {
		t.Helper()
		ch, err := st.CreateChannel(ctx, kind, name)
		if err != nil {
			t.Fatal(err)
		}
		return ch.ID
	}
	folder := create("folder", "Папка")
	first := create("text", "первый")
	outside := create("text", "снаружи")
	second := create("text", "второй")
	voice := create("voice", "Созвон")
	for _, id := range []int64{first, second, voice} {
		if err := st.SetChannelFolder(ctx, id, folder); err != nil {
			t.Fatal(err)
		}
	}
	before, err := st.Channel(ctx, outside)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MoveChannel(ctx, second, -1); err != nil {
		t.Fatal(err)
	}
	if err := st.MoveChannel(ctx, second, -1); err != nil {
		t.Fatal(err)
	}
	channels, err := st.Channels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var order []int64
	for _, ch := range channels {
		if ch.ID == outside && ch.Position != before.Position {
			t.Fatal("moving inside a folder changed the position of an outside channel")
		}
		if ch.FolderID == folder && ch.Kind == "text" {
			order = append(order, ch.ID)
		}
	}
	if !slices.Equal(order, []int64{second, first}) {
		t.Fatalf("text channels in folder: %v, want [%d %d]", order, second, first)
	}
}
