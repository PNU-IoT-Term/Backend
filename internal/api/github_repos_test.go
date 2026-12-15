package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// linkWithAPI links an account, then points g at a fake GitHub API served by h.
func linkWithAPI(t *testing.T, h http.HandlerFunc) (*GitHubAuth, *http.ServeMux, *http.Cookie) {
	t.Helper()
	g, mux := newTestGitHub(t)
	sess := link(t, mux)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok-good" {
			t.Errorf("Authorization = %q, want session token", got)
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	g.apiURL = srv.URL
	return g, mux, sess
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestGitHubListResponses(t *testing.T) {
	const reposTarget = "/api/v1/github/repos"
	const itemsTarget = "/api/v1/github/repos/o/r.x/items"
	tests := []struct {
		name, target, wantURI, upstream, want string
	}{
		{
			name: "repos", target: reposTarget, wantURI: "/user/repos?sort=updated&per_page=100",
			upstream: `[{"full_name":"o/r","description":null,"language":null,"private":true,"updated_at":"2026-12-14T14:09:38Z"}]`,
			want:     `[{"id":"o/r","description":"","language":"","private":true,"updatedAt":"2026-12-14T14:09:38Z"}]`,
		},
		{name: "no repos", target: reposTarget, wantURI: "/user/repos?sort=updated&per_page=100", upstream: `[]`, want: `[]`},
		{
			name: "items", target: itemsTarget, wantURI: "/repos/o/r.x/issues?state=all&sort=updated&per_page=100",
			upstream: `[
				{"number":4,"title":"merged","state":"closed","user":{"login":"a"},"labels":[{"name":"bug"}],"body":"b","html_url":"u4","updated_at":"2026-12-04T00:00:00Z","pull_request":{"merged_at":"2026-12-04T00:00:00Z"}},
				{"number":3,"title":"rejected","state":"closed","user":{"login":"a"},"labels":[],"body":null,"html_url":"u3","updated_at":"2026-12-03T00:00:00Z","pull_request":{"merged_at":null}},
				{"number":2,"title":"ghost","state":"open","user":null,"labels":[],"body":null,"html_url":"u2","updated_at":"2026-12-02T00:00:00Z"}
			]`,
			want: `[{"type":"pr","number":4,"title":"merged","state":"merged","author":"a","labels":["bug"],"body":"b","url":"u4","updatedAt":"2026-12-04T00:00:00Z"},` +
				`{"type":"pr","number":3,"title":"rejected","state":"closed","author":"a","labels":[],"body":"","url":"u3","updatedAt":"2026-12-03T00:00:00Z"},` +
				`{"type":"issue","number":2,"title":"ghost","state":"open","author":"","labels":[],"body":"","url":"u2","updatedAt":"2026-12-02T00:00:00Z"}]`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, mux, sess := linkWithAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.RequestURI != tc.wantURI {
					t.Errorf("upstream URI = %q, want %q", r.RequestURI, tc.wantURI)
				}
				writeRaw(t, w, tc.upstream)
			})
			resp := serve(t, mux, http.MethodGet, tc.target, sess)
			if got := readBody(t, resp); resp.StatusCode != http.StatusOK || got != tc.want {
				t.Errorf("status = %d body = %s\nwant 200 %s", resp.StatusCode, got, tc.want)
			}
		})
	}
}

func TestGitHubListUpstreamFailures(t *testing.T) {
	tests := []struct {
		name         string
		upstream     int
		want         int
		wantSessions int
	}{
		{name: "token revoked ends session", upstream: 401, want: 401, wantSessions: 0},
		{name: "repo missing", upstream: 404, want: 404, wantSessions: 1},
		{name: "rate limited", upstream: 403, want: 502, wantSessions: 1},
		{name: "github down", upstream: 500, want: 502, wantSessions: 1},
		{name: "malformed json", upstream: 200, want: 502, wantSessions: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g, mux, sess := linkWithAPI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.upstream)
				writeRaw(t, w, "<html>")
			})
			resp := serve(t, mux, http.MethodGet, "/api/v1/github/repos/o/r/items", sess)
			if resp.StatusCode != tc.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tc.want)
			}
			if len(g.sessions) != tc.wantSessions {
				t.Errorf("sessions = %d, want %d", len(g.sessions), tc.wantSessions)
			}
		})
	}
}

func TestGitHubListRejectsBeforeCallingGitHub(t *testing.T) {
	_, mux, sess := linkWithAPI(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected GitHub call %s", r.RequestURI)
	})

	for _, target := range []string{"/api/v1/github/repos", "/api/v1/github/repos/o/r/items"} {
		if resp := serve(t, mux, http.MethodGet, target); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s without session: status = %d, want 401", target, resp.StatusCode)
		}
	}
	for _, repo := range []string{"o/a%2Fb", "o/a%3Fb", "o%20o/r"} {
		if resp := serve(t, mux, http.MethodGet, "/api/v1/github/repos/"+repo+"/items", sess); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", repo, resp.StatusCode)
		}
	}
}
