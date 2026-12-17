package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

type fakeRepoStore struct {
	mu        sync.Mutex
	pageOrder []string
	pages     map[string]domain.RepoPage // keyed by lower(id)
	wsOrder   map[string][]string        // keyed by lower(login) -> []lower(id)
	listErr   error
	createErr error
	wsListErr error
	addErr    error
	removeErr error
}

func newFakeRepoStore() *fakeRepoStore {
	return &fakeRepoStore{
		pages:   map[string]domain.RepoPage{},
		wsOrder: map[string][]string{},
	}
}

func (f *fakeRepoStore) ListRepoPages(_ context.Context) ([]domain.RepoPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]domain.RepoPage, 0, len(f.pageOrder))
	for _, key := range f.pageOrder {
		p := f.pages[key]
		p.Env = slices.Clone(p.Env)
		out = append(out, p)
	}
	return out, nil
}

func (f *fakeRepoStore) CreateRepoPage(_ context.Context, page domain.RepoPage) (domain.RepoPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return domain.RepoPage{}, f.createErr
	}
	validated, err := domain.NewRepoPage(page.ID, page.Emoji, page.Description, page.Env)
	if err != nil {
		return domain.RepoPage{}, err
	}
	key := strings.ToLower(validated.ID)
	if _, exists := f.pages[key]; exists {
		return domain.RepoPage{}, fmt.Errorf("repo page already exists: %w", domain.ErrConflict)
	}
	validated.CreatedAt = time.Now().UTC().Round(0)
	f.pages[key] = validated
	f.pageOrder = append(f.pageOrder, key)
	out := validated
	out.Env = slices.Clone(validated.Env)
	return out, nil
}

func (f *fakeRepoStore) ListWorkspaceRepos(_ context.Context, githubLogin string) ([]domain.RepoPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wsListErr != nil {
		return nil, f.wsListErr
	}
	login, err := domain.ParseGitHubLogin(githubLogin)
	if err != nil {
		return nil, err
	}
	keys := f.wsOrder[strings.ToLower(login)]
	out := make([]domain.RepoPage, 0, len(keys))
	for _, key := range keys {
		p, ok := f.pages[key]
		if !ok {
			continue
		}
		p.Env = slices.Clone(p.Env)
		out = append(out, p)
	}
	return out, nil
}

func (f *fakeRepoStore) AddWorkspaceRepo(_ context.Context, githubLogin, repoID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addErr != nil {
		return f.addErr
	}
	login, err := domain.ParseGitHubLogin(githubLogin)
	if err != nil {
		return err
	}
	_, _, canonicalID, err := domain.ParseRepoID(repoID)
	if err != nil {
		return err
	}
	repoKey := strings.ToLower(canonicalID)
	if _, exists := f.pages[repoKey]; !exists {
		return fmt.Errorf("repo page: %w", domain.ErrNotFound)
	}
	loginKey := strings.ToLower(login)
	if !slices.Contains(f.wsOrder[loginKey], repoKey) {
		f.wsOrder[loginKey] = append(f.wsOrder[loginKey], repoKey)
	}
	return nil
}

func (f *fakeRepoStore) RemoveWorkspaceRepo(_ context.Context, githubLogin, repoID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removeErr != nil {
		return f.removeErr
	}
	login, err := domain.ParseGitHubLogin(githubLogin)
	if err != nil {
		return err
	}
	_, _, canonicalID, err := domain.ParseRepoID(repoID)
	if err != nil {
		return err
	}
	loginKey := strings.ToLower(login)
	repoKey := strings.ToLower(canonicalID)
	f.wsOrder[loginKey] = slices.DeleteFunc(f.wsOrder[loginKey], func(k string) bool {
		return k == repoKey
	})
	return nil
}

type fakeGitHubSessions struct {
	mu       sync.Mutex
	byCookie map[string]string
}

func newFakeGitHubSessions() *fakeGitHubSessions {
	return &fakeGitHubSessions{
		byCookie: map[string]string{
			"alice-cookie": "Alice",
			"bob-cookie":   "Bob",
		},
	}
}

func (f *fakeGitHubSessions) SessionLogin(r *http.Request) (string, bool) {
	c, err := r.Cookie("gh_session")
	if err != nil {
		return "", false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	login, ok := f.byCookie[c.Value]
	return login, ok
}

func newRepoTestMux(store api.RepoStore, sessions api.GitHubSessionResolver, logBuf *bytes.Buffer) *http.ServeMux {
	var logger *slog.Logger
	if logBuf != nil {
		logger = slog.New(slog.NewJSONHandler(logBuf, nil))
	}
	h := api.NewRepoHandler(store, sessions, logger)
	mux := http.NewServeMux()
	h.Register(mux)
	return mux
}

func withGitHubSession(req *http.Request, cookieVal string) *http.Request {
	if cookieVal != "" {
		req.AddCookie(&http.Cookie{Name: "gh_session", Value: cookieVal})
	}
	return req
}

func TestRepoAPIUnauthenticatedReturns401(t *testing.T) {
	t.Parallel()

	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{method: http.MethodGet, path: "/api/v1/repo-pages"},
		{method: http.MethodPost, path: "/api/v1/repo-pages", body: `{"id":"org/repo","emoji":"📦","description":"desc"}`},
		{method: http.MethodGet, path: "/api/v1/workspace/repos"},
		{method: http.MethodPut, path: "/api/v1/workspace/repos/org/repo"},
		{method: http.MethodDelete, path: "/api/v1/workspace/repos/org/repo"},
	}

	modes := []struct {
		name      string
		sessions  api.GitHubSessionResolver
		cookieVal string
	}{
		{name: "missing_cookie", sessions: newFakeGitHubSessions()},
		{name: "nil_resolver", sessions: nil, cookieVal: "alice-cookie"},
		{name: "typed_nil_github_auth", sessions: (*api.GitHubAuth)(nil), cookieVal: "alice-cookie"},
		{
			name: "empty_login_from_session",
			sessions: &fakeGitHubSessions{
				byCookie: map[string]string{"empty-cookie": ""},
			},
			cookieVal: "empty-cookie",
		},
		{
			name: "invalid_login_from_session",
			sessions: &fakeGitHubSessions{
				byCookie: map[string]string{"bad-cookie": "bad/login"},
			},
			cookieVal: "bad-cookie",
		},
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			store := newFakeRepoStore()
			mux := newRepoTestMux(store, mode.sessions, nil)

			for _, ep := range endpoints {
				req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
				withGitHubSession(req, mode.cookieVal)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)

				if rec.Code != http.StatusUnauthorized {
					t.Errorf("%s %s status = %d, want 401", ep.method, ep.path, rec.Code)
				}
				if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
					t.Errorf("%s %s Cache-Control = %q, want no-store", ep.method, ep.path, cc)
				}
				var body map[string]string
				if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
					t.Fatalf("%s %s decode error body: %v", ep.method, ep.path, err)
				}
				if body["error"] != "github not linked" {
					t.Errorf("%s %s error = %q, want %q", ep.method, ep.path, body["error"], "github not linked")
				}
			}
		})
	}
}

func TestRepoAPIGetRepoPages(t *testing.T) {
	t.Parallel()

	t.Run("empty returns empty JSON array", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		req := withGitHubSession(httptest.NewRequest(http.MethodGet, "/api/v1/repo-pages", nil), "alice-cookie")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", cc)
		}
		if strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("body = %q, want []", rec.Body.String())
		}
	})

	t.Run("returns created pages", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		if _, err := store.CreateRepoPage(t.Context(), domain.RepoPage{
			ID:          "PNU-IoT-Term/Frontend",
			Emoji:       "🖥️",
			Description: "프론트엔드",
			Env:         []string{"React 18", "Vite"},
		}); err != nil {
			t.Fatalf("seed repo page failed: %v", err)
		}
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		req := withGitHubSession(httptest.NewRequest(http.MethodGet, "/api/v1/repo-pages", nil), "alice-cookie")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var got []domain.RepoPage
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if len(got) != 1 || got[0].ID != "PNU-IoT-Term/Frontend" {
			t.Fatalf("got = %+v, want 1 Frontend page", got)
		}
	})

	t.Run("store error masks internal error and logs", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		store.listErr = errors.New("sqlite disk full /var/data/app.db")
		var logBuf bytes.Buffer
		mux := newRepoTestMux(store, newFakeGitHubSessions(), &logBuf)

		req := withGitHubSession(httptest.NewRequest(http.MethodGet, "/api/v1/repo-pages", nil), "alice-cookie")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "/var/data/app.db") {
			t.Fatalf("internal error leaked to client: %s", rec.Body.String())
		}
		if !strings.Contains(logBuf.String(), "sqlite disk full") {
			t.Fatalf("expected error logged, got: %s", logBuf.String())
		}
	})
}

func TestRepoAPICreateRepoPage(t *testing.T) {
	t.Parallel()

	t.Run("valid create returns 201", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		payload := `{"id":"PNU-IoT-Term/Frontend","emoji":"🖥️","description":"DevLedger 프론트엔드","env":["React 18","Vite","react 18"]}`
		req := withGitHubSession(httptest.NewRequest(http.MethodPost, "/api/v1/repo-pages", strings.NewReader(payload)), "alice-cookie")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", cc)
		}
		var got domain.RepoPage
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if got.ID != "PNU-IoT-Term/Frontend" || got.Owner != "PNU-IoT-Term" || got.Name != "Frontend" {
			t.Fatalf("unexpected identity: %+v", got)
		}
		if !slices.Equal(got.Env, []string{"React 18", "Vite"}) {
			t.Fatalf("got.Env = %v, want [React 18 Vite]", got.Env)
		}
		if got.CreatedAt.IsZero() {
			t.Fatal("CreatedAt is zero")
		}
	})

	t.Run("duplicate returns 409 with spec error message", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		if _, err := store.CreateRepoPage(t.Context(), domain.RepoPage{
			ID:          "PNU-IoT-Term/Frontend",
			Emoji:       "🖥️",
			Description: "기존 페이지",
		}); err != nil {
			t.Fatalf("seed repo page failed: %v", err)
		}
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		payload := `{"id":"pnu-iot-term/frontend","emoji":"📦","description":"중복"}`
		req := withGitHubSession(httptest.NewRequest(http.MethodPost, "/api/v1/repo-pages", strings.NewReader(payload)), "alice-cookie")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409", rec.Code)
		}
		var body map[string]string
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("decode error body: %v", err)
		}
		if body["error"] != "repo page already exists" {
			t.Fatalf("error = %q, want %q", body["error"], "repo page already exists")
		}
	})

	badRequests := []struct {
		name     string
		body     string
		mustHide string
	}{
		{name: "empty body", body: ``},
		{name: "invalid JSON", body: `{`},
		{name: "type mismatch", body: `{"id":123,"emoji":"📦","description":"desc"}`, mustHide: "createRepoPageRequest"},
		{name: "unknown field", body: `{"id":"org/repo","emoji":"📦","description":"desc","extra":1}`, mustHide: "extra"},
		{name: "trailing JSON", body: `{"id":"org/repo","emoji":"📦","description":"desc"}{}`},
		{name: "invalid repo id", body: `{"id":"bad","emoji":"📦","description":"desc"}`},
		{name: "empty emoji", body: `{"id":"org/repo","emoji":"","description":"desc"}`},
		{name: "empty description", body: `{"id":"org/repo","emoji":"📦","description":"   "}`},
		{name: "invalid env item", body: `{"id":"org/repo","emoji":"📦","description":"desc","env":[""]}`},
	}

	for _, tc := range badRequests {
		t.Run("400_"+tc.name, func(t *testing.T) {
			t.Parallel()
			store := newFakeRepoStore()
			mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

			req := withGitHubSession(httptest.NewRequest(http.MethodPost, "/api/v1/repo-pages", strings.NewReader(tc.body)), "alice-cookie")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", cc)
			}
			if tc.mustHide != "" && strings.Contains(rec.Body.String(), tc.mustHide) {
				t.Fatalf("400 error body leaked %q: %s", tc.mustHide, rec.Body.String())
			}
		})
	}

	t.Run("413 body too large", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		cases := []struct {
			name string
			body string
		}{
			{
				name: "oversized_field",
				body: `{"id":"org/repo","emoji":"📦","description":"` + strings.Repeat("a", 70*1024) + `"}`,
			},
			{
				name: "oversized_trailing_data",
				body: `{"id":"org/repo","emoji":"📦","description":"desc"}` + strings.Repeat(" ", 70*1024) + `{}`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				req := withGitHubSession(httptest.NewRequest(http.MethodPost, "/api/v1/repo-pages", strings.NewReader(tc.body)), "alice-cookie")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)

				if rec.Code != http.StatusRequestEntityTooLarge {
					t.Fatalf("status = %d, want 413 (body=%s)", rec.Code, rec.Body.String())
				}
				var body map[string]string
				if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
					t.Fatalf("decode 413 body: %v", err)
				}
				if body["error"] != "request body too large" {
					t.Fatalf("error = %q, want %q", body["error"], "request body too large")
				}
			})
		}
	})

	t.Run("500 masks unexpected store error", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		store.createErr = errors.New("db locked secret-path")
		var logBuf bytes.Buffer
		mux := newRepoTestMux(store, newFakeGitHubSessions(), &logBuf)

		payload := `{"id":"org/repo","emoji":"📦","description":"desc"}`
		req := withGitHubSession(httptest.NewRequest(http.MethodPost, "/api/v1/repo-pages", strings.NewReader(payload)), "alice-cookie")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret-path") {
			t.Fatalf("internal error leaked: %s", rec.Body.String())
		}
		if !strings.Contains(logBuf.String(), "db locked secret-path") {
			t.Fatalf("expected internal error logged, got: %s", logBuf.String())
		}
	})
}

func TestRepoAPIWorkspaceFlow(t *testing.T) {
	t.Parallel()

	t.Run("put list delete isolated per user", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		if _, err := store.CreateRepoPage(t.Context(), domain.RepoPage{
			ID:          "PNU-IoT-Term/Frontend",
			Emoji:       "🖥️",
			Description: "프론트",
		}); err != nil {
			t.Fatalf("seed repo page failed: %v", err)
		}
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		// Initially empty for alice
		req := withGitHubSession(httptest.NewRequest(http.MethodGet, "/api/v1/workspace/repos", nil), "alice-cookie")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("initial workspace status=%d body=%q", rec.Code, rec.Body.String())
		}

		// PUT adds page (204)
		req = withGitHubSession(httptest.NewRequest(http.MethodPut, "/api/v1/workspace/repos/PNU-IoT-Term/Frontend", nil), "alice-cookie")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("PUT status = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("PUT Cache-Control = %q, want no-store", cc)
		}

		// Alice sees it, Bob does not
		req = withGitHubSession(httptest.NewRequest(http.MethodGet, "/api/v1/workspace/repos", nil), "alice-cookie")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var aliceList []domain.RepoPage
		if err := json.NewDecoder(rec.Body).Decode(&aliceList); err != nil {
			t.Fatalf("decode alice workspace: %v", err)
		}
		if len(aliceList) != 1 || aliceList[0].ID != "PNU-IoT-Term/Frontend" {
			t.Fatalf("aliceList = %+v, want [PNU-IoT-Term/Frontend]", aliceList)
		}

		req = withGitHubSession(httptest.NewRequest(http.MethodGet, "/api/v1/workspace/repos", nil), "bob-cookie")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("bob workspace status=%d body=%q, want []", rec.Code, rec.Body.String())
		}

		// DELETE removes from alice workspace (204), shared page remains
		req = withGitHubSession(httptest.NewRequest(http.MethodDelete, "/api/v1/workspace/repos/PNU-IoT-Term/Frontend", nil), "alice-cookie")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE status = %d, want 204", rec.Code)
		}

		req = withGitHubSession(httptest.NewRequest(http.MethodGet, "/api/v1/workspace/repos", nil), "alice-cookie")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("alice workspace after delete = %q, want []", rec.Body.String())
		}

		req = withGitHubSession(httptest.NewRequest(http.MethodGet, "/api/v1/repo-pages", nil), "alice-cookie")
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var pages []domain.RepoPage
		if err := json.NewDecoder(rec.Body).Decode(&pages); err != nil {
			t.Fatalf("decode repo-pages: %v", err)
		}
		if len(pages) != 1 {
			t.Fatalf("shared repo pages len = %d, want 1", len(pages))
		}
	})

	t.Run("put missing page returns 404 with spec error message", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		req := withGitHubSession(httptest.NewRequest(http.MethodPut, "/api/v1/workspace/repos/PNU-IoT-Term/Missing", nil), "alice-cookie")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
		var body map[string]string
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("decode error body: %v", err)
		}
		if body["error"] != "repo page not found" {
			t.Fatalf("error = %q, want %q", body["error"], "repo page not found")
		}
	})

	t.Run("invalid owner or name path segments return 400", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			for _, path := range []string{
				"/api/v1/workspace/repos/bad@owner/repo",
				"/api/v1/workspace/repos/owner/bad@repo",
				"/api/v1/workspace/repos/%2e%2e/repo",
				"/api/v1/workspace/repos/owner/%2e%2e",
			} {
				req := withGitHubSession(httptest.NewRequest(method, path, nil), "alice-cookie")
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)

				if rec.Code != http.StatusBadRequest {
					t.Errorf("%s %s status = %d, want 400", method, path, rec.Code)
				}
			}
		}
	})

	t.Run("workspace store errors mask internal error", func(t *testing.T) {
		t.Parallel()
		store := newFakeRepoStore()
		store.wsListErr = errors.New("internal ws list error")
		store.addErr = errors.New("internal ws add error")
		store.removeErr = errors.New("internal ws remove error")
		mux := newRepoTestMux(store, newFakeGitHubSessions(), nil)

		cases := []struct {
			method string
			path   string
		}{
			{http.MethodGet, "/api/v1/workspace/repos"},
			{http.MethodPut, "/api/v1/workspace/repos/org/repo"},
			{http.MethodDelete, "/api/v1/workspace/repos/org/repo"},
		}
		for _, tc := range cases {
			req := withGitHubSession(httptest.NewRequest(tc.method, tc.path, nil), "alice-cookie")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("%s %s status = %d, want 500", tc.method, tc.path, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "internal ws") {
				t.Errorf("%s %s leaked internal error: %s", tc.method, tc.path, rec.Body.String())
			}
		}
	})
}

func TestGitHubAuthNilSessionLogin(t *testing.T) {
	t.Parallel()

	var gh *api.GitHubAuth
	req := httptest.NewRequest(http.MethodGet, "/api/v1/repo-pages", nil)
	if login, ok := gh.SessionLogin(req); ok || login != "" {
		t.Fatalf("nil GitHubAuth.SessionLogin() = (%q, %v), want (\"\", false)", login, ok)
	}
}
