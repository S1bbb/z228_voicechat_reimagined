package app

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"zalupa228local/internal/store"
)

func TestFolderAccessAppliesToChannelsAndFiles(t *testing.T) {
	h := testFolderHub(t)
	ctx := context.Background()
	st := h.opts.Store
	folder, err := st.CreateChannel(ctx, "folder", "Ядро")
	if err != nil {
		t.Fatal(err)
	}
	room, err := st.CreateChannel(ctx, "text", "Сборки")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetChannelRules(ctx, folder.ID, &store.ChannelRules{Members: []string{"алиса"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetChannelFolder(ctx, room.ID, folder.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteEmptyFolder(ctx, folder.ID); err == nil {
		t.Fatal("deleted a folder with a channel")
	}
	room, err = st.Channel(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !h.canSeeAs(ctx, "Алиса", false, true, room) || h.canSeeAs(ctx, "Борис", false, true, room) {
		t.Fatal("the channel did not inherit folder access")
	}
	const file = "/uploads/000000000000000000000001.txt"
	if err := st.BindAttachment(ctx, file, room.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if h.canDownload(ctx, file, "") {
		t.Fatal("public file endpoint bypassed folder access")
	}
	if err := st.SetChannelRules(ctx, room.ID, &store.ChannelRules{Members: []string{"борис"}}); err != nil {
		t.Fatal(err)
	}
	room, err = st.Channel(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if h.canSeeAs(ctx, "Алиса", false, true, room) || h.canSeeAs(ctx, "Борис", false, true, room) || !h.canSeeAs(ctx, "Админ", true, true, room) {
		t.Fatal("the folder and channel restrictions must both apply to ordinary users")
	}
}

func TestCreateChannelInFolderRequiresAccess(t *testing.T) {
	h := testFolderHub(t)
	ctx := context.Background()
	st := h.opts.Store
	folder, err := st.CreateChannel(ctx, "folder", "Команда")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetChannelRules(ctx, folder.ID, &store.ChannelRules{Members: []string{"алиса"}}); err != nil {
		t.Fatal(err)
	}
	guest := &session{nickname: "Гость", out: make(chan []byte, 4)}
	member := &session{nickname: "Алиса", accountVerified: true, out: make(chan []byte, 4)}
	create := inMsg{Type: "channel-create", FolderID: folder.ID, Kind: "text", Name: "Обсуждение"}
	h.handle(guest, &create)
	h.handle(member, &create)
	channels, err := st.Channels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, ch := range channels {
		if ch.Name == create.Name {
			count++
			if ch.FolderID != folder.ID || h.canSee(ctx, guest, ch) || !h.canSee(ctx, member, ch) {
				t.Fatalf("channel did not inherit folder access: %+v", ch)
			}
		}
	}
	if count != 1 {
		t.Fatalf("created %d channels, want one from the member with access", count)
	}
}

func TestDelegatedCreationPermissions(t *testing.T) {
	h := testFolderHub(t)
	ctx := context.Background()
	st := h.opts.Store
	admin := &session{nickname: "Админ", admin: true, out: make(chan []byte, 4)}
	delegate := &session{nickname: "Куратор", accountVerified: true, out: make(chan []byte, 4)}
	guest := &session{nickname: "Гость", out: make(chan []byte, 4)}
	command := func(s *session, m inMsg, want string) {
		t.Helper()
		h.handle(s, &m)
		var got struct{ Type string }
		select {
		case raw := <-s.out:
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
		default:
		}
		if got.Type != want {
			t.Fatalf("%s: %s returned %q, want %q", s.nickname, m.Type, got.Type, want)
		}
	}
	command(admin, inMsg{Type: "role-create", Name: "Кураторы", Keys: []string{PermCreateFolders, PermCreateChannels, PermCreateLabels}}, "role-created")
	roles, _, err := st.Roles(ctx)
	if err != nil || len(roles) != 1 {
		t.Fatalf("loading delegated role: %v, %v", roles, err)
	}
	if err := st.AssignRole(ctx, delegate.nickname, roles[0].ID); err != nil {
		t.Fatal(err)
	}
	command(guest, inMsg{Type: "channel-create", Kind: "text", Name: "Открытый"}, "channel-created")
	command(guest, inMsg{Type: "channel-create-policy", Value: true}, "error")
	command(admin, inMsg{Type: "channel-create-policy", Value: true}, "")
	h.channelCreateRestricted.Store(false)
	h.loadChannelCreatePolicy()
	command(guest, inMsg{Type: "channel-create", Kind: "text", Name: "Закрытый"}, "error")
	command(guest, inMsg{Type: "folder-create", Name: "Папка гостя"}, "error")
	command(guest, inMsg{Type: "role-create", Name: "Метка гостя"}, "error")
	command(delegate, inMsg{Type: "channel-create", Kind: "voice", Name: "Созвон"}, "channel-created")
	command(delegate, inMsg{Type: "folder-create", Name: "Проект"}, "")
	folders, err := st.Folders(ctx)
	if err != nil || len(folders) != 1 || folders[0].Name != "Проект" {
		t.Fatalf("loading created folder: %v, %v", folders, err)
	}
	command(delegate, inMsg{Type: "folder-access", ID: folders[0].ID, Value: true}, "error")
	command(delegate, inMsg{Type: "role-create", Name: "Подмена", Keys: []string{PermAdmin}}, "error")
	command(delegate, inMsg{Type: "role-create", Name: "Лаборатория", Text: "#abcdef"}, "role-created")
	command(delegate, inMsg{Type: "role-perms", ID: roles[0].ID, Keys: []string{PermAdmin}}, "error")
	command(delegate, inMsg{Type: "role-assign", ID: roles[0].ID, Name: guest.nickname}, "error")
	roles, _, err = st.Roles(ctx)
	if err != nil || len(roles) != 2 || roles[1].Name != "Лаборатория" || len(roles[1].Perms) != 0 {
		t.Fatalf("loading created label: %v, %v", roles, err)
	}
}

func TestLabelVisibilityRequiresRoleAndAnySelectedChannel(t *testing.T) {
	h := testFolderHub(t)
	const developer, tester, label = 1, 2, 3
	roles := []store.Role{
		{ID: developer}, {ID: tester},
		{ID: label, LabelVisibility: &store.LabelVisibility{RoleID: developer, ChannelIDs: []int64{20, 21}}},
	}
	for _, tt := range []struct {
		name     string
		role     int64
		verified bool
		visible  []store.Channel
		want     bool
	}{
		{"both conditions", developer, true, []store.Channel{{ID: 21}}, true},
		{"role only", developer, true, []store.Channel{{ID: 22}}, false},
		{"channel only", tester, true, []store.Channel{{ID: 20}}, false},
		{"unverified nickname", developer, false, []store.Channel{{ID: 20}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			payload := map[string]any{}
			h.addLabelVisibility(&session{nickname: "Участник", accountVerified: tt.verified}, payload, roles, map[string]int64{"участник": tt.role}, tt.visible)
			ids := payload["labelRoleIds"].([]int64)
			if !slices.Contains(ids, int64(developer)) || slices.Contains(ids, int64(label)) != tt.want {
				t.Fatalf("visible labels: %v", ids)
			}
		})
	}
}

func testFolderHub(t *testing.T) *Hub {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &Hub{opts: Options{Store: st}, guard: newGuard(), passwordSlots: make(chan struct{}, 1)}
}
