package app

import (
	"context"
	"errors"
	"testing"

	"zalupa228local/internal/store"
)

func TestSelfRegistrationProtectsExistingNicknames(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &Hub{
		opts: Options{Store: st, ServerPassword: "test-key"}, guard: newGuard(),
		sessions: make(map[string]*session), passwordSlots: make(chan struct{}, 1),
	}
	ctx := context.Background()
	device := func() *session { return &session{ip: "127.0.0.1", out: make(chan []byte, 32)} }
	hello := inMsg{
		Nickname: "Алиса", ClientID: "test-device-one", RegisterAccount: true,
		AccountPassword: "пароль для двух устройств",
	}
	if _, err := st.Seen(ctx, "АЛИСА"); err != nil {
		t.Fatal(err)
	}
	if !h.register(device(), &inMsg{Nickname: "Боб", ClientID: "guest-device", Password: "test-key", RegisterAccount: true}) {
		t.Fatal("registration without a password was rejected")
	}
	hello.Password = "test-key"
	if h.register(device(), &hello) {
		t.Fatal("registration could claim a legacy nickname")
	}
	hello.Nickname, hello.Password = "Ева", ""
	if h.register(device(), &hello) {
		t.Fatal("registration bypassed the server key")
	}
	if _, err := st.Account(ctx, hello.Nickname); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rejected registration created an account: %v", err)
	}
	hello.Password = "test-key"
	first := device()
	if !h.register(first, &hello) || !first.accountVerified {
		t.Fatal("registration with a password did not create a verified session")
	}
	hello.RegisterAccount, hello.Password, hello.ClientID = false, "", "test-device-two"
	second := device()
	if !h.register(second, &hello) || !second.accountVerified {
		t.Fatal("a registered account could not return on a second device")
	}
	hello.ClientID, hello.AccountPassword = "test-device-three", ""
	if h.register(device(), &hello) {
		t.Fatal("an unauthenticated device signed in under a protected nickname")
	}
}
