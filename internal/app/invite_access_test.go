package app

import (
	"context"
	"strings"
	"testing"

	"zalupa228local/internal/store"
)

func TestInviteAccessSurvivesRevocation(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &Hub{
		opts: Options{Store: st}, guard: newGuard(), sessions: make(map[string]*session),
		passwordSlots: make(chan struct{}, 1),
	}
	ctx := context.Background()
	const password = "пароль для двух устройств"
	if _, err := st.Seen(ctx, "Алиса"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAccountPassword(ctx, "Алиса", hashAccountPassword(password)); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateInvite(ctx, "team-invite", "", "admin", 2, 0); err != nil {
		t.Fatal(err)
	}
	newDevice := func() *session {
		return &session{ip: "127.0.0.1", out: make(chan []byte, 32)}
	}
	first := newDevice()
	hello := &inMsg{Nickname: "Алиса", ClientID: "test-device-one", Password: "team-invite", AccountPassword: password}
	if !h.register(first, hello) {
		t.Fatal("account could not enter with an invite")
	}
	guest := newDevice()
	guestHello := &inMsg{Nickname: "Тестировщик", ClientID: "test-guest-device", Password: "team-invite", RegisterAccount: true, AccountPassword: password}
	if !h.register(guest, guestHello) {
		t.Fatal("guest could not enter with an invite")
	}
	if err := st.DeleteInvite(ctx, "team-invite"); err != nil {
		t.Fatal(err)
	}
	hello.ClientID, hello.Password = "test-device-two", ""
	second := newDevice()
	if !h.register(second, hello) {
		t.Fatal("admitted account could not sign in with its password from another device")
	}
	if first.accountToken == "" || second.accountToken == "" || first.accountToken == second.accountToken || len(h.sessions) != 3 {
		t.Fatal("devices did not receive independent sessions")
	}
	h.unregister(guest)
	guestHello.RegisterAccount = false
	guestHello.Nickname, guestHello.Password = "тестировщик", ""
	if !h.register(newDevice(), guestHello) {
		t.Fatal("admitted guest could not return on the same device")
	}
	guestHello.RegisterAccount = true
	guestHello.Nickname, guestHello.ClientID, guestHello.Password = "Новичок", "test-uninvited-device", "team-invite"
	if h.register(newDevice(), guestHello) {
		t.Fatal("revoked invite let an uninvited device enter")
	}
}

func TestGuestCanTurnInviteAdmissionIntoPasswordLogin(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &Hub{
		opts: Options{Store: st}, guard: newGuard(), sessions: make(map[string]*session),
		passwordSlots: make(chan struct{}, 1),
	}
	ctx := context.Background()
	const nick, invite, password = "Алиса", "one-time-invite", "пароль для двух устройств"
	if err := st.CreateInvite(ctx, invite, "", "admin", 1, 0); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateInvite(ctx, "another-invite", "", "admin", 1, 0); err != nil {
		t.Fatal(err)
	}
	device := func() *session { return &session{ip: "127.0.0.1", out: make(chan []byte, 32)} }
	// Simulate a device admitted before passwords became mandatory.
	if err := st.GrantInviteAccess(ctx, "original-device", nick, invite, false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Seen(ctx, nick); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteInvite(ctx, invite); err != nil {
		t.Fatal(err)
	}
	returning := device()
	hello := &inMsg{Nickname: nick, ClientID: "original-device"}
	if h.register(returning, hello) || len(h.sessions) != 0 {
		t.Fatal("legacy login opened the chat without a password")
	}
	if msg := string(<-returning.out); !strings.Contains(msg, "setup-password") {
		t.Fatalf("missing first-password prompt: %s", msg)
	}
	hello.SetupPassword, hello.AccountPassword = true, password
	hello.ClientID, hello.Password = "another-device", "another-invite"
	if h.register(device(), hello) {
		t.Fatal("another device set the first password")
	}
	hello.ClientID, hello.Password = "original-device", ""
	if !h.register(returning, hello) {
		t.Fatal("first password failed on the original device")
	}
	if !returning.accountVerified || returning.accountToken == "" {
		t.Fatal("password creation did not verify the current session")
	}
	second := device()
	if !h.register(second, &inMsg{Nickname: nick, ClientID: "another-device", AccountPassword: password}) {
		t.Fatal("password login on a second device required the original invite")
	}
	if h.register(device(), &inMsg{Nickname: nick, ClientID: "third-device", AccountPassword: "неверный пароль"}) {
		t.Fatal("a wrong password was accepted")
	}
}

func TestPasswordProtectedServerAdmitsAccountAcrossDevices(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &Hub{
		opts: Options{Store: st, ServerPassword: "test-server-key"}, guard: newGuard(),
		sessions: make(map[string]*session), passwordSlots: make(chan struct{}, 1),
	}
	ctx := context.Background()
	const password = "пароль для двух устройств"
	if _, err := st.Seen(ctx, "Алиса"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAccountPassword(ctx, "Алиса", hashAccountPassword(password)); err != nil {
		t.Fatal(err)
	}
	device := func() *session { return &session{ip: "127.0.0.1", out: make(chan []byte, 16)} }
	hello := &inMsg{Nickname: "Алиса", ClientID: "test-device-one", AccountPassword: password}
	if h.register(device(), hello) {
		t.Fatal("account entered a closed server before admitting a key")
	}
	hello.Password = "test-server-key"
	if !h.register(device(), hello) {
		t.Fatal("account could not enter using the configured server key")
	}
	hello.ClientID, hello.Password = "test-device-two", ""
	if !h.register(device(), hello) || len(h.sessions) != 2 {
		t.Fatal("admitted account could not sign in simultaneously on a second device")
	}
}

func TestBanRevokesSharedInviteWithoutRemovingOtherParticipants(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &Hub{opts: Options{Store: st}, guard: newGuard(), sessions: make(map[string]*session), passwordSlots: make(chan struct{}, 1)}
	ctx := context.Background()
	const invite = "shared-invite"
	if err := st.CreateInvite(ctx, invite, "", "admin", 0, 0); err != nil {
		t.Fatal(err)
	}
	newSession := func() *session {
		return &session{ip: "127.0.0.1", out: make(chan []byte, 32)}
	}
	target, guest := newSession(), newSession()
	targetHello := &inMsg{Nickname: "Гость", ClientID: "banned-device", Password: invite, RegisterAccount: true, AccountPassword: "test-password"}
	if !h.register(target, targetHello) {
		t.Fatal("target could not enter with the shared invite")
	}
	guestHello := &inMsg{Nickname: "Участник", ClientID: "guest-device", Password: invite, RegisterAccount: true, AccountPassword: "test-password"}
	if !h.register(guest, guestHello) {
		t.Fatal("second participant could not enter with the shared invite")
	}
	h.unregister(target)
	admin := newSession()
	admin.nickname, admin.admin = "admin", true
	h.handleBans(admin, &inMsg{Type: "ban", Name: "гость"})
	if h.sessions[guest.id] != guest {
		t.Fatal("another participant's session was removed")
	}
	if banned, err := st.IsBanned(ctx, "Гость", "banned-device"); err != nil || !banned {
		t.Fatalf("target ban was not recorded: banned=%v err=%v", banned, err)
	}
	targetHello.RegisterAccount = false
	targetHello.Password = ""
	if h.register(newSession(), targetHello) {
		t.Fatal("banned target could still use their saved access")
	}
	if _, err := st.GetInvite(ctx, invite); err != store.ErrNotFound {
		t.Fatalf("shared invite was not revoked: %v", err)
	}
	h.unregister(guest)
	guestHello.RegisterAccount = false
	guestHello.Password = ""
	if !h.register(newSession(), guestHello) {
		t.Fatal("previously admitted participant could not reconnect after the ban")
	}
	if h.register(newSession(), &inMsg{Nickname: "Новичок", ClientID: "new-device", Password: invite, RegisterAccount: true, AccountPassword: "test-password"}) {
		t.Fatal("a new participant could use the revoked invite")
	}
}

func TestInviteHistoryAndMemberLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := &Hub{opts: Options{Store: st}, guard: newGuard(), sessions: make(map[string]*session), passwordSlots: make(chan struct{}, 1)}
	device := func() *session {
		return &session{ip: "127.0.0.1", out: make(chan []byte, 64), closing: make(chan struct{}), done: make(chan struct{})}
	}
	admin := device()
	admin.admin, admin.nickname = true, "admin"
	if err := st.CreateInvite(ctx, "team", "", "admin", 2, 0); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateInvite(ctx, "available", "", "admin", 1, 0); err != nil {
		t.Fatal(err)
	}
	hello := &inMsg{Nickname: "Первый", ClientID: "device-one", Password: "team", RegisterAccount: true, AccountPassword: "password"}
	first := device()
	if !h.register(first, hello) {
		t.Fatal("first seat")
	}
	h.unregister(first)
	hello.Nickname, hello.ClientID = "Второй", "device-two"
	another := device()
	if !h.register(another, hello) {
		t.Fatal("second seat")
	}
	h.unregister(another)
	if err := st.ArchiveInvites(ctx); err != nil {
		t.Fatal(err)
	}
	if list, err := st.Invites(ctx); err != nil || len(list) != 1 || list[0].Code != "available" {
		t.Fatalf("history cleanup: %+v %v", list, err)
	}
	hello.Nickname, hello.ClientID = "Третий", "device-three"
	if h.register(device(), hello) {
		t.Fatal("archiving reopened a full invite")
	}
	hello.Nickname, hello.RegisterAccount = "первый", false
	back := device()
	if !h.register(back, hello) {
		t.Fatal("old link failed on another device")
	}
	h.handle(admin, &inMsg{Type: "ban", Name: "Первый"})
	close(back.done)
	h.unregister(back)
	if members, err := st.Members(ctx, -1); err != nil || len(members) != 1 || members[0].Nickname != "Второй" {
		t.Fatalf("ban: %+v %v", members, err)
	}
	bans, err := st.Bans(ctx)
	if err != nil || len(bans) != 1 {
		t.Fatalf("bans: %+v %v", bans, err)
	}
	h.handle(admin, &inMsg{Type: "unban", ID: bans[0].ID})
	restored := device()
	if !h.register(restored, hello) {
		t.Fatal("unban failed")
	}
	cmd := &inMsg{Type: "member-delete", Name: "Первый"}
	h.handle(admin, cmd)
	cmd.Text = cmd.Name
	h.handle(device(), cmd)
	if _, err := st.Account(ctx, cmd.Name); err != nil {
		t.Fatal("unconfirmed or unauthorized deletion")
	}
	h.handle(admin, cmd)
	close(restored.done)
	h.unregister(restored)
	if _, err := st.AccountSession(ctx, restored.accountToken); err != store.ErrNotFound {
		t.Fatal("session survived deletion", err)
	}
	if _, err := st.Account(ctx, cmd.Name); err != store.ErrNotFound {
		t.Fatal("account survived deletion", err)
	}
	if _, err := st.Seen(ctx, cmd.Name); err != store.ErrNotFound {
		t.Fatal("deleted member returned", err)
	}
	hello.RegisterAccount, hello.Password = true, "available"
	if h.register(device(), hello) {
		t.Fatal("old DM identity could be reused")
	}
}
