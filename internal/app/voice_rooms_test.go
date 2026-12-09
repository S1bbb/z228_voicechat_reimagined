package app

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"zalupa228local/internal/sfu"
	"zalupa228local/internal/store"
)

func TestVoiceLimitAndLock(t *testing.T) {
	h, users := testVoiceHub(t)
	admin, first, second := users[0], users[1], users[2]
	ctx := context.Background()
	channel, err := h.opts.Store.CreateChannel(ctx, "voice", "Лобби")
	if err != nil {
		t.Fatal(err)
	}
	limit := 1
	setLimit := inMsg{Type: "voice-set-limit", ChannelID: channel.ID, VoiceLimit: &limit}
	h.handle(first, &setLimit)
	if !receivedVoiceEvent(t, first, "error", "") {
		t.Fatal("guest could change a permanent room's limit")
	}
	h.handle(admin, &setLimit)
	if saved, err := h.opts.Store.Channel(ctx, channel.ID); err != nil || saved.VoiceLimit != 1 {
		t.Fatalf("limit was not saved: %#v, %v", saved, err)
	}

	var starts sync.WaitGroup
	for _, s := range []*session{first, second} {
		starts.Add(1)
		go func() {
			defer starts.Done()
			h.handle(s, &inMsg{Type: "voice-join", ChannelID: channel.ID, JoinID: "initial"})
		}()
	}
	starts.Wait()
	occupants := voiceOccupants(h, channel.ID)
	if len(occupants) != 1 {
		t.Fatalf("expected one admission for one seat, got %d", len(occupants))
	}
	owner, other := first, second
	if occupants[0] == second {
		owner, other = second, first
	}
	if !receivedVoiceEvent(t, other, "voice-left", "voice-full") {
		t.Fatal("the losing join did not receive a full-room response")
	}
	limit = 2
	h.handle(admin, &setLimit)
	h.handle(other, &inMsg{Type: "voice-join", ChannelID: channel.ID, JoinID: "other"})
	h.handle(owner, &inMsg{Type: "voice-lock", ChannelID: channel.ID, Value: true})
	h.handle(other, &inMsg{Type: "voice-lock", ChannelID: channel.ID, Value: false})
	if !receivedVoiceEvent(t, other, "error", "") {
		t.Fatal("another occupant could release the lock")
	}
	h.handle(admin, &inMsg{Type: "voice-join", ChannelID: channel.ID, JoinID: "blocked"})
	if !receivedVoiceEvent(t, admin, "voice-left", "voice-locked") {
		t.Fatal("locked room admitted a new occupant")
	}
	h.handle(owner, &inMsg{Type: "voice-join", ChannelID: channel.ID, JoinID: "rejoin"})
	if len(voiceOccupants(h, channel.ID)) != 2 || !receivedVoiceEvent(t, owner, "voice-joined", "") {
		t.Fatal("the lock or limit interrupted an existing occupant")
	}
	h.handle(owner, &inMsg{Type: "voice-leave", JoinID: "initial"})
	_, roomState, err := h.channelState(ctx)
	if err != nil || roomState[channel.ID].VoiceLockOwnerID != owner.id {
		t.Fatal("a stale leave released the current session's lock")
	}
	h.handle(owner, &inMsg{Type: "voice-leave", JoinID: "rejoin"})
	h.handle(admin, &inMsg{Type: "voice-join", ChannelID: channel.ID, JoinID: "after-unlock"})
	if occupants = voiceOccupants(h, channel.ID); len(occupants) != 2 || !slices.Contains(occupants, admin) {
		t.Fatal("leaving did not unlock the room for new occupants")
	}
}

func TestTemporaryVoiceRoomClosesOnOwnerDisconnect(t *testing.T) {
	h, users := testVoiceHub(t)
	owner, guest := users[1], users[2]
	h.channelCreateRestricted.Store(true)
	limit := 2
	h.handle(owner, &inMsg{Type: "voice-temp-create", Name: "Созвон", VoiceLimit: &limit, JoinID: "create"})
	h.mu.Lock()
	id := owner.voiceChannel
	h.mu.Unlock()
	if id >= 0 {
		t.Fatalf("guest did not create and join a temporary room: %d", id)
	}
	ctx := context.Background()
	channels, metadata, err := h.channelState(ctx)
	if err != nil || !hasChannel(channels, id) || metadata[id].TemporaryOwnerID != owner.id {
		t.Fatal("temporary room was missing from channel state")
	}
	if _, err := h.opts.Store.Channel(ctx, id); err != store.ErrNotFound {
		t.Fatalf("temporary room was persisted: %v", err)
	}
	h.handle(guest, &inMsg{Type: "voice-join", ChannelID: id, JoinID: "guest"})
	h.handle(owner, &inMsg{Type: "voice-join", ChannelID: id, JoinID: "owner-refresh"})
	if got := len(voiceOccupants(h, id)); got != 2 {
		t.Fatalf("owner's same-session rejoin did not preserve the room: %d occupants", got)
	}
	h.handle(guest, &inMsg{Type: "voice-lock", ChannelID: id, Value: true})
	h.unregister(owner)
	channels, metadata, err = h.channelState(ctx)
	if err != nil || hasChannel(channels, id) || metadata[id].VoiceLockOwnerID != "" || len(voiceOccupants(h, id)) != 0 {
		t.Fatal("owner disconnect did not clean up the room and its lock")
	}
	if !receivedVoiceEvent(t, guest, "voice-left", "voice-room-closed") {
		t.Fatal("guest was not notified of the room closing")
	}
	h.handle(guest, &inMsg{Type: "voice-join", ChannelID: id, JoinID: "stale"})
	if !receivedVoiceEvent(t, guest, "voice-left", "voice-not-found") {
		t.Fatal("a closed temporary room accepted a new join")
	}
}

func testVoiceHub(t *testing.T) (*Hub, []*session) {
	t.Helper()
	h := testFolderHub(t)
	voice, err := sfu.New(sfu.Config{})
	if err != nil {
		t.Fatal(err)
	}
	h.opts.SFU = voice
	h.sessions = make(map[string]*session)
	users := []*session{
		{id: "admin", nickname: "Админ", admin: true, out: make(chan []byte, 128)},
		{id: "alice", nickname: "Алиса", out: make(chan []byte, 128)},
		{id: "bob", nickname: "Борис", out: make(chan []byte, 128)},
	}
	for _, s := range users {
		h.sessions[s.id] = s
	}
	t.Cleanup(func() {
		for _, s := range users {
			h.voiceLeave(s, "")
		}
	})
	return h, users
}

func voiceOccupants(h *Hub, id int64) []*session {
	h.mu.Lock()
	defer h.mu.Unlock()
	var occupants []*session
	for _, s := range h.sessions {
		if s.voiceChannel == id {
			occupants = append(occupants, s)
		}
	}
	return occupants
}

func receivedVoiceEvent(t *testing.T, s *session, typ, code string) bool {
	t.Helper()
	for {
		select {
		case raw := <-s.out:
			var msg struct{ Type, Code string }
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatal(err)
			}
			if msg.Type == typ && msg.Code == code {
				return true
			}
		default:
			return false
		}
	}
}
