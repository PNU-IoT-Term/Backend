package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	githubStateCookie   = "gh_oauth_state"
	githubSessionCookie = "gh_session"
	githubCookiePath    = "/api/v1/github"
	githubStateMaxAge   = 10 * 60 // seconds
	githubDonePath      = "/mypage/settings"
	githubMaxBody       = 1024 * 1024
)

// GitHubAuth implements the GitHub OAuth web flow and remembers linked accounts per browser session.
type GitHubAuth struct {
	clientID     string
	clientSecret string
	logger       *slog.Logger
	client       *http.Client

	authorizeURL string
	tokenURL     string
	apiURL       string

	// ponytail: in-memory sessions are lost on restart and not shared across replicas; move to SQLite if either matters.
	mu       sync.Mutex
	sessions map[string]githubSession
}

type githubSession struct {
	token string
	login string
}

// NewGitHubAuth returns a GitHubAuth that talks to github.com with the given OAuth App credentials.
func NewGitHubAuth(clientID, clientSecret string, logger *slog.Logger) *GitHubAuth {
	return &GitHubAuth{
		clientID:     clientID,
		clientSecret: clientSecret,
		logger:       logger,
		client:       &http.Client{Timeout: 5 * time.Second},
		authorizeURL: "https://github.com/login/oauth/authorize",
		tokenURL:     "https://github.com/login/oauth/access_token",
		apiURL:       "https://api.github.com",
		sessions:     map[string]githubSession{},
	}
}

// Register mounts the GitHub account linking routes on mux.
func (g *GitHubAuth) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/github/login", g.login)
	mux.HandleFunc("GET /api/v1/github/callback", g.callback)
	mux.HandleFunc("GET /api/v1/github/me", g.me)
	mux.HandleFunc("DELETE /api/v1/github/session", g.logout)
}

func setGitHubCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     githubCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode, // Lax so the cookie survives the top-level redirect back from github.com
	})
}

// login handles GET /api/v1/github/login by redirecting to GitHub's consent page.
func (g *GitHubAuth) login(w http.ResponseWriter, r *http.Request) {
	state := rand.Text()
	setGitHubCookie(w, githubStateCookie, state, githubStateMaxAge)
	q := url.Values{"client_id": {g.clientID}, "scope": {"repo"}, "state": {state}}
	http.Redirect(w, r, g.authorizeURL+"?"+q.Encode(), http.StatusFound)
}

// callback handles GET /api/v1/github/callback: verifies state, exchanges the code and starts a session.
func (g *GitHubAuth) callback(w http.ResponseWriter, r *http.Request) {
	setGitHubCookie(w, githubStateCookie, "", -1) // state is single-use

	q := r.URL.Query()
	stateCookie, err := r.Cookie(githubStateCookie)
	if err != nil || q.Get("state") == "" ||
		subtle.ConstantTimeCompare([]byte(stateCookie.Value), []byte(q.Get("state"))) != 1 {
		g.fail(w, r, "invalid oauth state", nil)
		return
	}
	code := q.Get("code")
	if code == "" {
		// GitHub sends ?error=access_denied when the user cancels.
		g.fail(w, r, "missing oauth code", fmt.Errorf("github error %q", q.Get("error")))
		return
	}

	token, err := g.exchange(r.Context(), code)
	if err != nil {
		g.fail(w, r, "token exchange failed", err)
		return
	}
	login, err := g.fetchLogin(r.Context(), token)
	if err != nil {
		g.fail(w, r, "fetch github user failed", err)
		return
	}

	id := rand.Text()
	g.mu.Lock()
	if old, err := r.Cookie(githubSessionCookie); err == nil {
		delete(g.sessions, old.Value)
	}
	g.sessions[id] = githubSession{token: token, login: login}
	g.mu.Unlock()

	setGitHubCookie(w, githubSessionCookie, id, 0)
	http.Redirect(w, r, githubDonePath, http.StatusFound)
}

func (g *GitHubAuth) fail(w http.ResponseWriter, r *http.Request, reason string, err error) {
	attrs := []any{slog.String("reason", reason)}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	g.logger.Warn("github oauth callback failed", attrs...)
	http.Redirect(w, r, githubDonePath+"?github=error", http.StatusFound)
}

// me handles GET /api/v1/github/me and returns the linked GitHub login.
func (g *GitHubAuth) me(w http.ResponseWriter, r *http.Request) {
	s, ok := g.session(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "github not linked"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"login": s.login})
}

// logout handles DELETE /api/v1/github/session and forgets the linked account.
func (g *GitHubAuth) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(githubSessionCookie); err == nil {
		g.mu.Lock()
		delete(g.sessions, c.Value)
		g.mu.Unlock()
	}
	setGitHubCookie(w, githubSessionCookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (g *GitHubAuth) session(r *http.Request) (githubSession, bool) {
	c, err := r.Cookie(githubSessionCookie)
	if err != nil {
		return githubSession{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.sessions[c.Value]
	return s, ok
}

func (g *GitHubAuth) exchange(ctx context.Context, code string) (string, error) {
	form := url.Values{"client_id": {g.clientID}, "client_secret": {g.clientSecret}, "code": {code}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	var body struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := g.doJSON(req, &body); err != nil {
		return "", err
	}
	if body.AccessToken == "" {
		// GitHub answers 200 with an error field for a bad or expired code.
		return "", fmt.Errorf("no access token: %q", body.Error)
	}
	return body.AccessToken, nil
}

func (g *GitHubAuth) fetchLogin(ctx context.Context, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.apiURL+"/user", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")

	var user struct {
		Login string `json:"login"`
	}
	if err := g.doJSON(req, &user); err != nil {
		return "", err
	}
	if user.Login == "" {
		return "", fmt.Errorf("empty github login")
	}
	return user.Login, nil
}

func (g *GitHubAuth) doJSON(req *http.Request, v any) error {
	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: status %d", req.Method, req.URL.Path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, githubMaxBody)).Decode(v)
}
