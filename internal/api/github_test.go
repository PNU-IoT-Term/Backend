package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// newTestGitHub wires GitHubAuth to a fake GitHub that accepts code "good" and returns login "octocat".
func newTestGitHub(t *testing.T) (*GitHubAuth, *http.ServeMux) {
	t.Helper()
	fake := http.NewServeMux()
	fake.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("client_id") != "id" || r.FormValue("client_secret") != "secret" || r.FormValue("code") != "good" {
			json.NewEncoder(w).Encode(map[string]string{"error": "bad_verification_code"})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
	})
	fake.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"login": "octocat"})
	})
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	g := NewGitHubAuth("id", "secret", slog.New(slog.DiscardHandler))
	g.tokenURL = srv.URL + "/login/oauth/access_token"
	g.apiURL = srv.URL

	mux := http.NewServeMux()
	g.Register(mux)
	return g, mux
}

func serve(mux *http.ServeMux, method, target string, cookies ...*http.Cookie) *http.Response {
	req := httptest.NewRequest(method, target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Result()
}

func cookie(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestGitHubLoginRedirectsWithState(t *testing.T) {
	_, mux := newTestGitHub(t)

	resp := serve(mux, http.MethodGet, "/api/v1/github/login")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Host != "github.com" || loc.Query().Get("client_id") != "id" {
		t.Errorf("Location = %s, want github.com authorize with client_id=id", loc)
	}
	state := cookie(resp, githubStateCookie)
	if state == nil || state.Value == "" || state.Value != loc.Query().Get("state") {
		t.Errorf("state cookie %v does not match state param %q", state, loc.Query().Get("state"))
	}
	if !state.HttpOnly || !state.Secure {
		t.Errorf("state cookie must be HttpOnly and Secure: %+v", state)
	}
}

func TestGitHubCallbackFailures(t *testing.T) {
	stateCookie := &http.Cookie{Name: githubStateCookie, Value: "s1"}
	tests := []struct {
		name    string
		target  string
		cookies []*http.Cookie
	}{
		{name: "no state cookie", target: "/api/v1/github/callback?state=s1&code=good"},
		{name: "state mismatch", target: "/api/v1/github/callback?state=other&code=good", cookies: []*http.Cookie{stateCookie}},
		{name: "empty state", target: "/api/v1/github/callback?code=good", cookies: []*http.Cookie{{Name: githubStateCookie, Value: ""}}},
		{name: "user denied", target: "/api/v1/github/callback?state=s1&error=access_denied", cookies: []*http.Cookie{stateCookie}},
		{name: "bad code", target: "/api/v1/github/callback?state=s1&code=bad", cookies: []*http.Cookie{stateCookie}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g, mux := newTestGitHub(t)
			resp := serve(mux, http.MethodGet, tc.target, tc.cookies...)
			if got := resp.Header.Get("Location"); got != githubDonePath+"?github=error" {
				t.Errorf("Location = %q, want error redirect", got)
			}
			if c := cookie(resp, githubSessionCookie); c != nil {
				t.Errorf("unexpected session cookie %+v", c)
			}
			if len(g.sessions) != 0 {
				t.Errorf("sessions = %d, want 0", len(g.sessions))
			}
		})
	}
}

func TestGitHubLinkFlow(t *testing.T) {
	_, mux := newTestGitHub(t)

	if resp := serve(mux, http.MethodGet, "/api/v1/github/me"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me before link: status = %d, want 401", resp.StatusCode)
	}

	resp := serve(mux, http.MethodGet, "/api/v1/github/callback?state=s1&code=good",
		&http.Cookie{Name: githubStateCookie, Value: "s1"})
	if got := resp.Header.Get("Location"); got != githubDonePath {
		t.Fatalf("Location = %q, want %q", got, githubDonePath)
	}
	sess := cookie(resp, githubSessionCookie)
	if sess == nil || sess.Value == "" || !sess.HttpOnly || !sess.Secure {
		t.Fatalf("session cookie = %+v, want HttpOnly Secure with value", sess)
	}

	resp = serve(mux, http.MethodGet, "/api/v1/github/me", sess)
	var body map[string]string
	json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusOK || body["login"] != "octocat" {
		t.Fatalf("me after link: status = %d body = %v, want 200 octocat", resp.StatusCode, body)
	}

	if resp = serve(mux, http.MethodDelete, "/api/v1/github/session", sess); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("logout: status = %d, want 204", resp.StatusCode)
	}
	if resp = serve(mux, http.MethodGet, "/api/v1/github/me", sess); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("me after logout: status = %d, want 401", resp.StatusCode)
	}
}
