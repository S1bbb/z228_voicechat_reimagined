package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const gitLabCallback = "/auth/gitlab/callback"
const gitLabStateCookie = "z228_gitlab_state"

type GitLabOAuthOptions struct {
	BaseURL      string
	ClientID     string
	ClientSecret string
	RedirectURI  string
}

type gitLabOAuth struct {
	base, clientID, clientSecret string
	callback                     *url.URL
	client                       *http.Client
}

func oauthURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return nil
	}
	if u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1") {
		return u
	}
	return nil
}

func newGitLabOAuth(opts GitLabOAuthOptions) *gitLabOAuth {
	if opts.ClientID == "" && opts.ClientSecret == "" && opts.RedirectURI == "" {
		return nil
	}
	base, callback := oauthURL(opts.BaseURL), oauthURL(opts.RedirectURI)
	if base == nil || callback == nil || callback.Path != gitLabCallback || opts.ClientID == "" || opts.ClientSecret == "" {
		log.Print("GitLab OAuth: проверьте GITLAB_OAUTH_URL, CLIENT_ID, CLIENT_SECRET и REDIRECT_URI")
		return nil
	}
	return &gitLabOAuth{
		base: strings.TrimRight(base.String(), "/"), clientID: opts.ClientID, clientSecret: opts.ClientSecret, callback: callback,
		client: &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (h *Hub) AuthInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]bool{"gitlab": h.oauth != nil && strings.EqualFold(h.oauth.callback.Host, r.Host)})
}

func (h *Hub) GitLabOAuthStart(w http.ResponseWriter, r *http.Request) {
	o := h.oauth
	if o == nil || !strings.EqualFold(r.Host, o.callback.Host) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	state, verifier := randomHex(24), randomHex(32)
	challenge := sha256.Sum256([]byte(verifier))
	http.SetCookie(w, o.stateCookie(state+"."+verifier, 600))
	params := url.Values{
		"client_id": {o.clientID}, "redirect_uri": {o.callback.String()}, "response_type": {"code"}, "scope": {"read_user"},
		"state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, o.base+"/oauth/authorize?"+params.Encode(), http.StatusSeeOther)
}

func (o *gitLabOAuth) stateCookie(value string, age int) *http.Cookie {
	return &http.Cookie{Name: gitLabStateCookie, Value: value, Path: "/auth/gitlab", MaxAge: age, Secure: o.callback.Scheme == "https", HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

func (h *Hub) GitLabOAuthCallback(w http.ResponseWriter, r *http.Request) {
	o := h.oauth
	if o == nil || !strings.EqualFold(r.Host, o.callback.Host) {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	state, err := r.Cookie(gitLabStateCookie)
	if err != nil {
		http.Redirect(w, r, "/?loginError=gitlab", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, o.stateCookie("", -1))
	nonce, verifier, _ := strings.Cut(state.Value, ".")
	query := r.URL.Query()
	if len(verifier) != 64 || len(nonce) != 48 || subtle.ConstantTimeCompare([]byte(nonce), []byte(query.Get("state"))) != 1 || query.Get("code") == "" {
		http.Redirect(w, r, "/?loginError=gitlab", http.StatusSeeOther)
		return
	}
	id, username, err := o.gitLabIdentity(r.Context(), query.Get("code"), verifier)
	if err != nil {
		http.Redirect(w, r, "/?loginError=gitlab", http.StatusSeeOther)
		return
	}
	candidates := []string{fmt.Sprintf("GitLab-%d", id), "GitLab-" + randomHex(8)}
	if nick, ok := normalizeNick(username); ok {
		candidates = append([]string{nick}, candidates...)
	}
	nick, err := h.opts.Store.GitLabAccount(r.Context(), fmt.Sprintf("%s#%d", o.base, id), candidates)
	if err != nil {
		http.Redirect(w, r, "/?loginError=gitlab", http.StatusSeeOther)
		return
	}
	token := randomHex(32)
	if err := h.opts.Store.AddAccountSession(r.Context(), nick, token, time.Now().Add(accountSessionTTL)); err != nil {
		http.Redirect(w, r, "/?loginError=gitlab", http.StatusSeeOther)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: gitLabSessionCookie, Value: token, Path: "/", MaxAge: int(accountSessionTTL.Seconds()),
		Secure: o.callback.Scheme == "https", HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, "/?login=gitlab", http.StatusSeeOther)
}

func (o *gitLabOAuth) gitLabIdentity(ctx context.Context, code, verifier string) (int64, string, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier},
		"client_id": {o.clientID}, "client_secret": {o.clientSecret}, "redirect_uri": {o.callback.String()},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.base+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var token struct {
		AccessToken string `json:"access_token"`
	}
	if err := o.readJSON(req, &token); err != nil || token.AccessToken == "" {
		return 0, "", fmt.Errorf("GitLab OAuth token unavailable")
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, o.base+"/api/v4/user", nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	var info struct {
		ID       int64  `json:"id"`
		Username string `json:"username"`
	}
	if err := o.readJSON(req, &info); err != nil || info.ID <= 0 {
		return 0, "", fmt.Errorf("GitLab user unavailable")
	}
	return info.ID, info.Username, nil
}

func (o *gitLabOAuth) readJSON(req *http.Request, target any) error {
	res, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("GitLab HTTP status %d", res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(target)
}
