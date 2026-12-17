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
	githubStatePath     = "/api/v1/github" // state cookie only needs to reach the callback
	githubSessionPath   = "/api/v1"        // session cookie is read by every /api/v1 route
	githubStateMaxAge   = 10 * 60          // seconds
	githubSessionTTL    = 24 * time.Hour
	githubMaxSessions   = 512
	githubDonePath      = "/mypage/settings"
	githubLoginDonePath = "/mypage"
	githubMaxBody       = 16 * 1024 * 1024 // a page of 100 issues carries their full bodies
	// githubCallbackTimeout bounds both GitHub calls together, below the server's 10s WriteTimeout.
	githubCallbackTimeout = 8 * time.Second
)

// GitHubAuth implements the GitHub OAuth web flow and remembers linked accounts per browser session.
// The same flow logs the user in when the browser has no valid login yet.
type GitHubAuth struct {
	clientID     string
	clientSecret string
	authH        *AuthHandler
	logger       *slog.Logger
	client       *http.Client

	authorizeURL string
	tokenURL     string
	apiURL       string

	now             func() time.Time
	callbackTimeout time.Duration

	// NOTE: in-memory sessions are lost on restart and not shared across replicas; move to SQLite if either matters.
	mu       sync.Mutex
	sessions map[string]githubSession
}

type githubSession struct {
	token   string
	login   string
	expires time.Time
}

// NewGitHubAuth returns a GitHubAuth that talks to github.com with the given OAuth App credentials.
// authH issues the login cookie when GitHub is used to log in.
func NewGitHubAuth(clientID, clientSecret string, authH *AuthHandler, logger *slog.Logger) *GitHubAuth {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &GitHubAuth{
		clientID:        clientID,
		clientSecret:    clientSecret,
		authH:           authH,
		logger:          logger,
		client:          &http.Client{Timeout: 5 * time.Second},
		authorizeURL:    "https://github.com/login/oauth/authorize",
		tokenURL:        "https://github.com/login/oauth/access_token",
		apiURL:          "https://api.github.com",
		now:             time.Now,
		callbackTimeout: githubCallbackTimeout,
		sessions:        map[string]githubSession{},
	}
}

// Register mounts the GitHub account linking routes on mux.
func (g *GitHubAuth) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/github/login", g.login)
	mux.HandleFunc("GET /api/v1/github/callback", g.callback)
	mux.HandleFunc("GET /api/v1/github/me", g.me)
	mux.HandleFunc("DELETE /api/v1/github/session", g.logout)
	mux.HandleFunc("GET /api/v1/github/repos", g.listRepos)
	mux.HandleFunc("GET /api/v1/github/repos/{owner}/{name}/items", g.listItems)
}

func setGitHubCookie(w http.ResponseWriter, name, value, path string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode, // Lax so the cookie survives the top-level redirect back from github.com
	})
}

// login handles GET /api/v1/github/login by redirecting to GitHub's consent page.
func (g *GitHubAuth) login(w http.ResponseWriter, r *http.Request) {
	state := rand.Text()
	setGitHubCookie(w, githubStateCookie, state, githubStatePath, githubStateMaxAge)
	q := url.Values{"client_id": {g.clientID}, "scope": {"repo"}, "state": {state}}
	http.Redirect(w, r, g.authorizeURL+"?"+q.Encode(), http.StatusFound)
}

// callback handles GET /api/v1/github/callback: verifies state, exchanges the code and starts a session.
// A logged-in user only gets the GitHub account linked; anyone else is logged in as that GitHub user.
func (g *GitHubAuth) callback(w http.ResponseWriter, r *http.Request) {
	setGitHubCookie(w, githubStateCookie, "", githubStatePath, -1) // state is single-use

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

	ctx, cancel := context.WithTimeout(r.Context(), g.callbackTimeout)
	defer cancel()
	token, err := g.exchange(ctx, code)
	if err != nil {
		g.fail(w, r, "token exchange failed", err)
		return
	}
	ghUser, err := g.fetchUser(ctx, token)
	if err != nil {
		g.fail(w, r, "fetch github user failed", err)
		return
	}

	donePath := githubDonePath
	if _, loggedIn := g.authH.authenticateUserID(r); !loggedIn {
		user, err := g.authH.users.EnsureGitHubUser(ctx, ghUser.ID, ghUser.Login)
		if err != nil {
			g.fail(w, r, "github login failed", err)
			return
		}
		if err := g.authH.issueSessionCookie(w, user); err != nil {
			g.fail(w, r, "github login failed", err)
			return
		}
		donePath = githubLoginDonePath
	}

	old := ""
	if c, err := r.Cookie(githubSessionCookie); err == nil {
		old = c.Value
	}
	id := g.addSession(old, token, ghUser.Login)
	setGitHubCookie(w, githubSessionCookie, id, githubSessionPath, int(githubSessionTTL/time.Second))
	http.Redirect(w, r, donePath, http.StatusFound)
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
	g.endSession(w, r)
	w.WriteHeader(http.StatusNoContent)
}

// endSession forgets the request's session and deletes its cookie.
func (g *GitHubAuth) endSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(githubSessionCookie); err == nil {
		g.mu.Lock()
		delete(g.sessions, c.Value)
		g.mu.Unlock()
	}
	setGitHubCookie(w, githubSessionCookie, "", githubSessionPath, -1)
}

func (g *GitHubAuth) session(r *http.Request) (githubSession, bool) {
	c, err := r.Cookie(githubSessionCookie)
	if err != nil {
		return githubSession{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.sessions[c.Value]
	if ok && !g.now().Before(s.expires) {
		delete(g.sessions, c.Value)
		return githubSession{}, false
	}
	return s, ok
}

// SessionLogin returns the authenticated GitHub login for r, or ("", false) when unlinked or disabled.
func (g *GitHubAuth) SessionLogin(r *http.Request) (string, bool) {
	if g == nil {
		return "", false
	}
	s, ok := g.session(r)
	if !ok {
		return "", false
	}
	return s.login, true
}

// addSession stores a new session replacing old, keeping at most githubMaxSessions live ones, and returns its id.
func (g *GitHubAuth) addSession(old, token, login string) string {
	id := rand.Text()
	now := g.now()

	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.sessions, old)
	for k, s := range g.sessions {
		if !now.Before(s.expires) {
			delete(g.sessions, k)
		}
	}
	// NOTE: O(n) scan per eviction, fine at 512; use a heap or list if the cap grows a lot.
	for len(g.sessions) >= githubMaxSessions {
		oldest := ""
		for k, s := range g.sessions {
			if oldest == "" || s.expires.Before(g.sessions[oldest].expires) {
				oldest = k
			}
		}
		delete(g.sessions, oldest)
	}
	g.sessions[id] = githubSession{token: token, login: login, expires: now.Add(githubSessionTTL)}
	return id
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

type githubUser struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

func (g *GitHubAuth) fetchUser(ctx context.Context, token string) (githubUser, error) {
	var user githubUser
	if err := g.getAPI(ctx, token, "/user", &user); err != nil {
		return githubUser{}, err
	}
	if user.Login == "" {
		return githubUser{}, fmt.Errorf("empty github login")
	}
	return user, nil
}

// getAPI decodes the GitHub REST API response for path into v.
func (g *GitHubAuth) getAPI(ctx context.Context, token, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.apiURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	return g.doJSON(req, v)
}

// githubStatusError is a non-200 status code returned by GitHub.
type githubStatusError int

func (e githubStatusError) Error() string { return fmt.Sprintf("status %d", int(e)) }

func (g *GitHubAuth) doJSON(req *http.Request, v any) error {
	resp, err := g.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: %w", req.Method, req.URL.Path, githubStatusError(resp.StatusCode))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, githubMaxBody)).Decode(v)
}
