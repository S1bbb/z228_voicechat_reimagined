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
