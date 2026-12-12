package app

import (
	"context"
	"errors"
	"strings"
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
	if h.register(device(), &inMsg{Nickname: "Боб", ClientID: "guest-device", Password: "test-key", RegisterAccount: true}) {
		t.Fatal("registration without a password succeeded")
	}
	hello.Password = "test-key"
	if h.register(device(), &hello) {
		t.Fatal("registration could claim a legacy nickname")
	}
	legacy := hello
	legacy.RegisterAccount, legacy.SetupPassword = false, true
	if h.register(device(), &legacy) {
		t.Fatal("an invite alone claimed a legacy nickname with no device binding")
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
	prompt := device()
	if h.register(prompt, &hello) {
		t.Fatal("an unauthenticated device signed in under a protected nickname")
	}
	if msg := string(<-prompt.out); !strings.Contains(msg, "enter-password") {
		t.Fatalf("missing password prompt: %s", msg)
	}
	hello.ClientID, hello.AccountToken = "test-device-one", first.accountToken
	h.unregister(first)
	resumed := device()
	if !h.register(resumed, &hello) || !resumed.accountVerified || resumed.accountToken != hello.AccountToken {
		t.Fatal("a valid saved session required another password")
	}
}

func TestChangeOwnPasswordKeepsOnlyCurrentSession(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &Hub{
		opts: Options{Store: st}, guard: newGuard(),
		sessions: make(map[string]*session), passwordSlots: make(chan struct{}, 1),
	}
	device := func() *session { return &session{ip: "127.0.0.1", out: make(chan []byte, 32)} }
	first, second := device(), device()
	hello := inMsg{Nickname: "Алиса", ClientID: "device-one", RegisterAccount: true, AccountPassword: "1234"}
	if !h.register(first, &hello) {
		t.Fatal("registration failed")
	}
	hello.RegisterAccount, hello.ClientID = false, "device-two"
	if !h.register(second, &hello) {
		t.Fatal("second login failed")
	}
	h.unregister(second)
	change := inMsg{Type: "account-password-change", Password: "wrong", AccountPassword: "5678"}
	h.handle(first, &change)
	ctx := context.Background()
	if _, err := st.AccountSession(ctx, second.accountToken); err != nil {
		t.Fatal("incorrect current password revoked a session")
	}
	change.Password = "1234"
	h.handle(first, &change)
	if _, err := st.AccountSession(ctx, first.accountToken); err != nil {
		t.Fatal("current session expired")
	}
	if _, err := st.AccountSession(ctx, second.accountToken); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("old session survived password change")
	}
	if h.register(device(), &hello) {
		t.Fatal("old password still accepted")
	}
	hello.AccountPassword = change.AccountPassword
	if !h.register(device(), &hello) {
		t.Fatal("new password rejected")
	}
}
