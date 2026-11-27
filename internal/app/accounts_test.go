package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"zalupa228local/internal/store"
)

func testAccountHub(t *testing.T) *Hub {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return &Hub{opts: Options{Store: st}, guard: newGuard(), passwordSlots: make(chan struct{}, 1)}
}

func TestPasswordEnrollmentProtectsHistoryAndSessions(t *testing.T) {
	h := testAccountHub(t)
	ctx := context.Background()
	st := h.opts.Store
	if _, err := st.Seen(ctx, "Старый ник"); err != nil {
		t.Fatal(err)
	}
	const password = "локальный пароль для теста"
	req := &inMsg{Nickname: "Старый ник", AccountPassword: password, RegisterAccount: true}
	s := &session{ip: "127.0.0.1"}
	if _, msg := h.accountCredentials(ctx, s, req, "unknown-test-browser"); !strings.Contains(msg, "есть история") {
		t.Fatalf("legacy nickname not protected: %s", msg)
	}
	if err := st.SetAccountPassword(ctx, req.Nickname, hashAccountPassword(password)); err != nil {
		t.Fatal(err)
	}
	req.RegisterAccount = false
	login, msg := h.accountCredentials(ctx, s, req, "known-test-browser")
	if msg != "" || login.nick != req.Nickname {
		t.Fatalf("password login failed: %s", msg)
	}
	if err := h.completeAccount(ctx, &login); err != nil {
		t.Fatal(err)
	}
	nick, err := st.AccountSession(ctx, login.token)
	if err != nil || nick != req.Nickname {
		t.Fatalf("session does not resolve: %v", err)
	}
	if err := st.SetAccountPassword(ctx, nick, hashAccountPassword("новый пароль владельца")); err != nil {
		t.Fatal(err)
	}
	if _, err = st.AccountSession(ctx, login.token); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("password reset retained the old session: %v", err)
	}
}

func TestGitLabOAuthStateAndPKCE(t *testing.T) {
	var challenge atomic.Value
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/token":
			sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if r.FormValue("code") != "local-code" || challenge.Load() != base64.RawURLEncoding.EncodeToString(sum[:]) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"access_token":"test-profile-access"}`)
		case "/api/v4/user":
			if r.Header.Get("Authorization") != "Bearer test-profile-access" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"id":42,"username":"gitlab-test"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer provider.Close()
	h := testAccountHub(t)
	const redirect = "http://localhost:31082/auth/gitlab/callback"
	h.oauth = newGitLabOAuth(GitLabOAuthOptions{BaseURL: provider.URL, ClientID: "test-id", ClientSecret: "test-secret", RedirectURI: redirect})
	if h.oauth == nil {
		t.Fatal("test OAuth configuration rejected")
	}
	if _, err := h.opts.Store.Seen(context.Background(), "gitlab-test"); err != nil {
		t.Fatal(err)
	}
	start := httptest.NewRecorder()
	h.GitLabOAuthStart(start, httptest.NewRequest(http.MethodGet, "http://localhost:31082/auth/gitlab/start", nil))
	location, err := url.Parse(start.Header().Get("Location"))
	if err != nil || start.Code != http.StatusSeeOther {
		t.Fatalf("authorization request failed: %v", err)
	}
	q := location.Query()
	challenge.Store(q.Get("code_challenge"))
	cookies := start.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || q.Get("scope") != "read_user" || q.Get("code_challenge_method") != "S256" {
		t.Fatal("authorization request lacks PKCE or state cookie")
	}
	callback := func(state string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, redirect+"?code=local-code&state="+state, nil)
		r.AddCookie(cookies[0])
		w := httptest.NewRecorder()
		h.GitLabOAuthCallback(w, r)
		return w
	}
	if w := callback("spoofed-state"); w.Header().Get("Location") != "/?loginError=gitlab" {
		t.Fatal("unmatched OAuth state accepted")
	}
	w := callback(q.Get("state"))
	if w.Header().Get("Location") != "/?login=gitlab" {
		t.Fatal("OAuth callback failed")
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == gitLabSessionCookie && c.HttpOnly {
			nick, err := h.opts.Store.AccountSession(context.Background(), c.Value)
			if err != nil || nick != "GitLab-42" {
				t.Fatalf("OAuth should not take over the existing nickname: %q %v", nick, err)
			}
			return
		}
	}
	t.Fatal("OAuth session cookie missing")
}
