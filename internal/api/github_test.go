package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/auth"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

// githubUserStore is a UserStore that only supports GitHub logins.
type githubUserStore struct {
	UserStore
	err   error
	calls atomic.Int32
}

func (s *githubUserStore) EnsureGitHubUser(_ context.Context, githubID int64, login string) (domain.User, error) {
	s.calls.Add(1)
	if s.err != nil {
		return domain.User{}, s.err
	}
	u, err := domain.NewGitHubUser(githubID, login)
	u.ID = 7
	return u, err
}

// newTestGitHub wires GitHubAuth to a fake GitHub that follows the real OAuth contract.
// Token exchange: code "good" (and the failure codes below) yield token "tok-<code>"; other codes get bad_verification_code.
// Special codes: "token5xx" (500), "tokenjson" (malformed JSON), "emptytoken" (200 with empty access_token).
// GET /user: "tok-good" is octocat; "tok-user5xx" 502, "tok-userjson" malformed JSON, "tok-nologin" empty login,
// "tok-userslow" hangs until the request is canceled.
func newTestGitHub(t *testing.T) (*GitHubAuth, *http.ServeMux) {
	t.Helper()
	fake := http.NewServeMux()
	fake.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/json" {
			t.Errorf("token request Accept = %q, want application/json", r.Header.Get("Accept"))
		}
		if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("token request Content-Type = %q, want application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
		}
		if r.URL.RawQuery != "" {
			t.Errorf("token request leaks parameters in URL query: %q", r.URL.RawQuery)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse token request form: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.PostForm.Get("client_id") != "id" || r.PostForm.Get("client_secret") != "secret" {
			writeFake(t, w, map[string]string{"error": "incorrect_client_credentials"})
			return
		}
		switch code := r.PostForm.Get("code"); code {
		case "good", "user5xx", "userjson", "nologin", "userslow":
			writeFake(t, w, map[string]string{"access_token": "tok-" + code})
		case "token5xx":
			w.WriteHeader(http.StatusInternalServerError)
		case "tokenjson":
			writeRaw(t, w, "{not json")
		case "emptytoken":
			writeFake(t, w, map[string]string{"access_token": ""})
		default:
			writeFake(t, w, map[string]string{"error": "bad_verification_code"})
		}
	})
	fake.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("Authorization") {
		case "Bearer tok-userslow":
			<-r.Context().Done() // hang until the client gives up
		case "Bearer tok-good":
			writeFake(t, w, map[string]any{"id": 583231, "login": "octocat"})
		case "Bearer tok-user5xx":
			w.WriteHeader(http.StatusBadGateway)
		case "Bearer tok-userjson":
			writeRaw(t, w, "<html>")
		case "Bearer tok-nologin":
			writeFake(t, w, map[string]string{"login": ""})
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	})
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	tokens, err := auth.NewHS256([]byte("0123456789abcdef0123456789abcdef"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	authH := NewAuthHandler(&githubUserStore{}, tokens, nil, nil)
	g := NewGitHubAuth("id", "secret", authH, slog.New(slog.DiscardHandler))
	g.tokenURL = srv.URL + "/login/oauth/access_token"
	g.apiURL = srv.URL

	mux := http.NewServeMux()
	g.Register(mux)
	return g, mux
}

func writeFake(t *testing.T, w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("fake github encode: %v", err)
	}
}

func writeRaw(t *testing.T, w http.ResponseWriter, s string) {
	if _, err := io.WriteString(w, s); err != nil {
		t.Errorf("fake github write: %v", err)
	}
}

func serve(t *testing.T, mux *http.ServeMux, method, target string, cookies ...*http.Cookie) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Result()
}

func cookie(t *testing.T, resp *http.Response, name string) *http.Cookie {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// link runs a successful callback and returns the session cookie.
func link(t *testing.T, mux *http.ServeMux) *http.Cookie {
	t.Helper()
	resp := serve(t, mux, http.MethodGet, "/api/v1/github/callback?state=s1&code=good",
		&http.Cookie{Name: githubStateCookie, Value: "s1"})
	sess := cookie(t, resp, githubSessionCookie)
	if sess == nil || sess.Value == "" {
		t.Fatalf("link: no session cookie, Location = %q", resp.Header.Get("Location"))
	}
	return sess
}

func assertStateCookieCleared(t *testing.T, resp *http.Response) {
	t.Helper()
	c := cookie(t, resp, githubStateCookie)
	if c == nil || c.MaxAge >= 0 || c.Path != githubStatePath {
		t.Errorf("state cookie = %+v, want deletion (MaxAge < 0) at Path %s", c, githubStatePath)
	}
}

func TestGitHubLoginRedirectsWithState(t *testing.T) {
	_, mux := newTestGitHub(t)

	resp := serve(t, mux, http.MethodGet, "/api/v1/github/login")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Host != "github.com" || loc.Query().Get("client_id") != "id" || loc.Query().Get("scope") != "repo" {
		t.Errorf("Location = %s, want github.com authorize with client_id=id scope=repo", loc)
	}
	state := cookie(t, resp, githubStateCookie)
	if state == nil || state.Value == "" || state.Value != loc.Query().Get("state") {
		t.Fatalf("state cookie %v does not match state param %q", state, loc.Query().Get("state"))
	}
	if !state.HttpOnly || !state.Secure || state.SameSite != http.SameSiteLaxMode ||
		state.Path != "/api/v1/github" || state.MaxAge != 600 {
		t.Errorf("state cookie = %+v, want HttpOnly Secure SameSite=Lax Path=/api/v1/github MaxAge=600", state)
	}
}

func TestGitHubCallbackFailures(t *testing.T) {
	withState := []*http.Cookie{{Name: githubStateCookie, Value: "s1"}}
	cb := func(q string) string { return "/api/v1/github/callback?state=s1&" + q }
	tests := []struct {
		name    string
		target  string
		cookies []*http.Cookie
	}{
		{name: "no state cookie", target: cb("code=good")},
		{name: "state mismatch", target: "/api/v1/github/callback?state=other&code=good", cookies: withState},
		{name: "empty state", target: "/api/v1/github/callback?code=good", cookies: []*http.Cookie{{Name: githubStateCookie, Value: ""}}},
		{name: "user denied", target: cb("error=access_denied"), cookies: withState},
		{name: "empty code", target: cb("code="), cookies: withState},
		{name: "bad code", target: cb("code=bad"), cookies: withState},
		{name: "token endpoint 5xx", target: cb("code=token5xx"), cookies: withState},
		{name: "token endpoint malformed json", target: cb("code=tokenjson"), cookies: withState},
		{name: "empty access token", target: cb("code=emptytoken"), cookies: withState},
		{name: "user endpoint 5xx", target: cb("code=user5xx"), cookies: withState},
		{name: "user endpoint malformed json", target: cb("code=userjson"), cookies: withState},
		{name: "empty login", target: cb("code=nologin"), cookies: withState},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g, mux := newTestGitHub(t)
			resp := serve(t, mux, http.MethodGet, tc.target, tc.cookies...)
			if resp.StatusCode != http.StatusFound {
				t.Errorf("status = %d, want 302", resp.StatusCode)
			}
			if got := resp.Header.Get("Location"); got != githubDonePath+"?github=error" {
				t.Errorf("Location = %q, want error redirect", got)
			}
			assertStateCookieCleared(t, resp)
			if c := cookie(t, resp, githubSessionCookie); c != nil {
				t.Errorf("unexpected session cookie %+v", c)
			}
			if c := cookie(t, resp, AuthCookieName); c != nil {
				t.Errorf("unexpected login cookie %+v", c)
			}
			if len(g.sessions) != 0 {
				t.Errorf("sessions = %d, want 0", len(g.sessions))
			}
		})
	}
}

func TestGitHubLinkFlow(t *testing.T) {
	_, mux := newTestGitHub(t)

	if resp := serve(t, mux, http.MethodGet, "/api/v1/github/me"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me before link: status = %d, want 401", resp.StatusCode)
	}

	resp := serve(t, mux, http.MethodGet, "/api/v1/github/callback?state=s1&code=good",
		&http.Cookie{Name: githubStateCookie, Value: "s1"})
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("callback status = %d, want 302", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != githubLoginDonePath {
		t.Fatalf("Location = %q, want %q", got, githubLoginDonePath)
	}
	assertStateCookieCleared(t, resp)
	sess := cookie(t, resp, githubSessionCookie)
	if sess == nil || sess.Value == "" || !sess.HttpOnly || !sess.Secure ||
		sess.SameSite != http.SameSiteLaxMode || sess.Path != "/api/v1" || sess.MaxAge != 24*60*60 {
		t.Fatalf("session cookie = %+v, want HttpOnly Secure SameSite=Lax Path=/api/v1 MaxAge=86400 with value", sess)
	}

	resp = serve(t, mux, http.MethodGet, "/api/v1/github/me", sess)
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode me body: %v", err)
	}
	if resp.StatusCode != http.StatusOK || body["login"] != "octocat" {
		t.Fatalf("me after link: status = %d body = %v, want 200 octocat", resp.StatusCode, body)
	}

	resp = serve(t, mux, http.MethodDelete, "/api/v1/github/session", sess)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout: status = %d, want 204", resp.StatusCode)
	}
	if c := cookie(t, resp, githubSessionCookie); c == nil || c.MaxAge >= 0 || c.Path != "/api/v1" {
		t.Errorf("logout session cookie = %+v, want deletion (MaxAge < 0) at Path /api/v1", c)
	}
	if resp = serve(t, mux, http.MethodGet, "/api/v1/github/me", sess); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me after logout: status = %d, want 401", resp.StatusCode)
	}
}

func TestGitHubCallbackLogsInOnlyWhenLoggedOut(t *testing.T) {
	const target = "/api/v1/github/callback?state=s1&code=good"
	state := &http.Cookie{Name: githubStateCookie, Value: "s1"}

	t.Run("logged out: issues a login cookie for the github user", func(t *testing.T) {
		g, mux := newTestGitHub(t)
		c := cookie(t, serve(t, mux, http.MethodGet, target, state), AuthCookieName)
		if c == nil || !c.HttpOnly || !c.Secure || c.Path != authCookiePath {
			t.Fatalf("login cookie = %+v, want HttpOnly Secure Path=%s", c, authCookiePath)
		}
		claims, err := g.authH.tokens.Verify(c.Value)
		if err != nil || claims.Subject != "7" || claims.Role != domain.RoleMember {
			t.Errorf("claims = %+v, err = %v, want subject 7 with role member", claims, err)
		}
	})

	t.Run("logged in: links only and keeps the current account", func(t *testing.T) {
		g, mux := newTestGitHub(t)
		tok, err := g.authH.tokens.Sign(1, domain.RoleAdmin)
		if err != nil {
			t.Fatal(err)
		}
		resp := serve(t, mux, http.MethodGet, target, state, &http.Cookie{Name: AuthCookieName, Value: tok})
		if got := resp.Header.Get("Location"); got != githubDonePath {
			t.Errorf("Location = %q, want %q", got, githubDonePath)
		}
		if c := cookie(t, resp, AuthCookieName); c != nil {
			t.Errorf("login cookie replaced: %+v", c)
		}
		if cookie(t, resp, githubSessionCookie) == nil {
			t.Error("github session cookie missing")
		}
		if n := g.authH.users.(*githubUserStore).calls.Load(); n != 0 {
			t.Errorf("EnsureGitHubUser calls = %d, want 0", n)
		}
	})

	t.Run("invalid login cookie counts as logged out", func(t *testing.T) {
		_, mux := newTestGitHub(t)
		resp := serve(t, mux, http.MethodGet, target, state, &http.Cookie{Name: AuthCookieName, Value: "garbage"})
		if c := cookie(t, resp, AuthCookieName); c == nil || c.Value == "" {
			t.Errorf("login cookie = %+v, want a new one", c)
		}
	})

	t.Run("store failure: no cookies", func(t *testing.T) {
		g, mux := newTestGitHub(t)
		g.authH.users.(*githubUserStore).err = errors.New("db down")
		resp := serve(t, mux, http.MethodGet, target, state)
		if got := resp.Header.Get("Location"); got != githubDonePath+"?github=error" {
			t.Errorf("Location = %q, want error redirect", got)
		}
		if cookie(t, resp, AuthCookieName) != nil || cookie(t, resp, githubSessionCookie) != nil {
			t.Error("cookies issued although login failed")
		}
	})
}

func TestGitHubSessionExpiresAfterTTL(t *testing.T) {
	g, mux := newTestGitHub(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }

	sess := link(t, mux)

	now = now.Add(githubSessionTTL - time.Second)
	if resp := serve(t, mux, http.MethodGet, "/api/v1/github/me", sess); resp.StatusCode != http.StatusOK {
		t.Fatalf("me just before TTL: status = %d, want 200", resp.StatusCode)
	}

	now = now.Add(time.Second)
	if resp := serve(t, mux, http.MethodGet, "/api/v1/github/me", sess); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me at TTL: status = %d, want 401", resp.StatusCode)
	}
	if len(g.sessions) != 0 {
		t.Errorf("expired session not deleted: sessions = %d", len(g.sessions))
	}
}

func TestGitHubSessionCapEvictsOldest(t *testing.T) {
	g, _ := newTestGitHub(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }

	ids := make([]string, githubMaxSessions)
	for i := range ids {
		ids[i] = g.addSession("", "tok", fmt.Sprint(i))
		now = now.Add(time.Second)
	}
	newest := g.addSession("", "tok", "newest")

	if len(g.sessions) != githubMaxSessions {
		t.Fatalf("sessions = %d, want %d", len(g.sessions), githubMaxSessions)
	}
	if _, ok := g.sessions[ids[0]]; ok {
		t.Error("oldest session was not evicted")
	}
	for _, id := range append(ids[1:], newest) {
		if _, ok := g.sessions[id]; !ok {
			t.Fatalf("session %s evicted, want only the oldest gone", id)
		}
	}
}

func TestGitHubSessionCapPrunesExpiredFirst(t *testing.T) {
	g, _ := newTestGitHub(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }

	stale := []string{g.addSession("", "tok", "stale1"), g.addSession("", "tok", "stale2")}
	now = now.Add(time.Hour)
	ids := make([]string, githubMaxSessions-len(stale))
	for i := range ids {
		ids[i] = g.addSession("", "tok", fmt.Sprint(i))
	}
	now = now.Add(githubSessionTTL - time.Hour) // only the stale ones have expired
	g.addSession("", "tok", "new")

	for _, id := range stale {
		if _, ok := g.sessions[id]; ok {
			t.Error("expired session not pruned")
		}
	}
	if _, ok := g.sessions[ids[0]]; !ok {
		t.Error("live session evicted although expired ones could be pruned")
	}
	if want := githubMaxSessions - len(stale) + 1; len(g.sessions) != want {
		t.Errorf("sessions = %d, want %d", len(g.sessions), want)
	}
}

func TestGitHubConcurrentRequests(t *testing.T) {
	g, mux := newTestGitHub(t)

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			resp := serve(t, mux, http.MethodGet, "/api/v1/github/callback?state=s1&code=good",
				&http.Cookie{Name: githubStateCookie, Value: "s1"})
			sess := cookie(t, resp, githubSessionCookie)
			if sess == nil {
				t.Errorf("callback: no session cookie, Location = %q", resp.Header.Get("Location"))
				return
			}
			if resp := serve(t, mux, http.MethodGet, "/api/v1/github/me", sess); resp.StatusCode != http.StatusOK {
				t.Errorf("me: status = %d, want 200", resp.StatusCode)
			}
			serve(t, mux, http.MethodDelete, "/api/v1/github/session", sess)
		})
	}
	wg.Wait()

	if len(g.sessions) != 0 {
		t.Errorf("sessions = %d, want 0 after every logout", len(g.sessions))
	}
}

func TestGitHubCallbackDeadlineCoversBothCalls(t *testing.T) {
	g, mux := newTestGitHub(t)
	g.callbackTimeout = 50 * time.Millisecond

	start := time.Now()
	resp := serve(t, mux, http.MethodGet, "/api/v1/github/callback?state=s1&code=userslow",
		&http.Cookie{Name: githubStateCookie, Value: "s1"})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("callback took %v, want it cut off by callbackTimeout", elapsed)
	}
	if got := resp.Header.Get("Location"); got != githubDonePath+"?github=error" {
		t.Errorf("Location = %q, want error redirect", got)
	}
}

func TestNewGitHubAuthNilLoggerDoesNotPanic(t *testing.T) {
	g := NewGitHubAuth("id", "secret", nil, nil)
	mux := http.NewServeMux()
	g.Register(mux)

	resp := serve(t, mux, http.MethodGet, "/api/v1/github/callback?state=x") // fails and logs
	if got := resp.Header.Get("Location"); got != githubDonePath+"?github=error" {
		t.Errorf("Location = %q, want error redirect", got)
	}
}
