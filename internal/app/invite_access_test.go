package app

import (
	"context"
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
	guestHello := &inMsg{Nickname: "Тестировщик", ClientID: "test-guest-device", Password: "team-invite"}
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
	guestHello.Nickname, guestHello.Password = "тестировщик", ""
	if !h.register(newDevice(), guestHello) {
		t.Fatal("admitted guest could not return on the same device")
	}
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
	first := device()
	if !h.register(first, &inMsg{Nickname: nick, ClientID: "original-device", Password: invite, RegisterAccount: true}) {
		t.Fatal("guest could not accept an invite")
	}
	if h.register(device(), &inMsg{Nickname: "Боб", ClientID: "original-device", Password: invite}) {
		t.Fatal("one-time invite admitted a second nickname on the same device")
	}
	h.unregister(first)
	if h.register(device(), &inMsg{Nickname: "АЛИСА", ClientID: "another-device", Password: "another-invite"}) {
		t.Fatal("another device claimed the admitted guest nickname")
	}
	if err := st.DeleteInvite(ctx, invite); err != nil {
		t.Fatal(err)
	}
	returning := device()
	if !h.register(returning, &inMsg{Nickname: nick, ClientID: "original-device"}) {
		t.Fatal("the original device could not return without the invite")
	}
	h.handle(returning, &inMsg{Type: "account-password-create", AccountPassword: password})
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
	h := &Hub{opts: Options{Store: st}, guard: newGuard(), sessions: make(map[string]*session)}
	ctx := context.Background()
	const invite = "shared-invite"
	if err := st.CreateInvite(ctx, invite, "", "admin", 0, 0); err != nil {
		t.Fatal(err)
	}
	newSession := func() *session {
		return &session{ip: "127.0.0.1", out: make(chan []byte, 32)}
	}
	target, guest := newSession(), newSession()
	targetHello := &inMsg{Nickname: "Гость", ClientID: "banned-device", Password: invite}
	if !h.register(target, targetHello) {
		t.Fatal("target could not enter with the shared invite")
	}
	guestHello := &inMsg{Nickname: "Участник", ClientID: "guest-device", Password: invite}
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
	targetHello.Password = ""
	if h.register(newSession(), targetHello) {
		t.Fatal("banned target could still use their saved access")
	}
	if _, err := st.GetInvite(ctx, invite); err != store.ErrNotFound {
		t.Fatalf("shared invite was not revoked: %v", err)
	}
	h.unregister(guest)
	guestHello.Password = ""
	if !h.register(newSession(), guestHello) {
		t.Fatal("previously admitted participant could not reconnect after the ban")
	}
	if h.register(newSession(), &inMsg{Nickname: "Новичок", ClientID: "new-device", Password: invite}) {
		t.Fatal("a new participant could use the revoked invite")
	}
}
