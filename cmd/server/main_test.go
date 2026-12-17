package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/auth"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
	"github.com/PNU-IoT-Term/Backend/internal/store/sqlite"
)

const testJWTSecret = "0123456789abcdef0123456789abcdef"

func testLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func testStore(t *testing.T) api.Store {
	t.Helper()
	s, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

type spyCloser struct {
	mu      sync.Mutex
	calls   int
	err     error
	onClose func()
}

func (c *spyCloser) Close() error {
	c.mu.Lock()
	c.calls++
	onClose := c.onClose
	err := c.err
	c.mu.Unlock()

	if onClose != nil {
		onClose()
	}
	return err
}

func (c *spyCloser) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestHealthzEndpoint(t *testing.T) {
	t.Run("GET /healthz returns 200 OK JSON", func(t *testing.T) {
		mux := newMux(testStore(t), nil, nil, nil, nil, testLogger())
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
		}
		if body := rec.Body.String(); body != healthzResponse {
			t.Fatalf("body = %q, want %q", body, healthzResponse)
		}
	})

	t.Run("HEAD /healthz returns 200 OK with empty body and no warnings", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		mux := newMux(testStore(t), nil, nil, nil, nil, logger)

		req := httptest.NewRequest(http.MethodHead, "/healthz", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
		}
		if body := rec.Body.String(); body != "" {
			t.Fatalf("HEAD body = %q, want empty", body)
		}
		if logBuf.Len() != 0 {
			t.Fatalf("unexpected log output on HEAD /healthz: %s", logBuf.String())
		}
	})

	t.Run("POST /healthz returns 405 Method Not Allowed", func(t *testing.T) {
		mux := newMux(testStore(t), nil, nil, nil, nil, testLogger())
		req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
		}
	})
}

func TestNewMuxRegistersAPIRoutes(t *testing.T) {
	mux := newMux(testStore(t), nil, nil, nil, nil, testLogger())

	for _, path := range []string{"/readyz", "/api/v1/tags"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want %d", path, rec.Code, http.StatusOK)
		}
	}
}

func TestNewMuxGitHubRoutes(t *testing.T) {
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/github/login"},
		{http.MethodGet, "/api/v1/github/callback"},
		{http.MethodGet, "/api/v1/github/me"},
		{http.MethodDelete, "/api/v1/github/session"},
	}

	t.Run("non-nil GitHubAuth registers routes", func(t *testing.T) {
		mux := newMux(testStore(t), nil, api.NewGitHubAuth("id", "secret", nil, testLogger()), nil, nil, testLogger())
		for _, r := range routes {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
			if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
				t.Errorf("%s %s status = %d, want route registered", r.method, r.path, rec.Code)
			}
		}
	})

	t.Run("nil GitHubAuth leaves routes unregistered", func(t *testing.T) {
		mux := newMux(testStore(t), nil, nil, nil, nil, testLogger())
		for _, r := range routes {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s status = %d, want 404", r.method, r.path, rec.Code)
			}
		}
	})
}

func TestNewMuxAuthRoutes(t *testing.T) {
	s, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	jwtCodec, err := auth.NewHS256([]byte(testJWTSecret), auth.DefaultTokenTTL)
	if err != nil {
		t.Fatalf("NewHS256 failed: %v", err)
	}
	hasher, err := auth.NewPasswordHasher(auth.MinPBKDF2Iterations)
	if err != nil {
		t.Fatalf("NewPasswordHasher failed: %v", err)
	}
	authH := api.NewAuthHandler(s, jwtCodec, hasher, testLogger())

	routes := []struct{ method, path string }{
		{http.MethodPost, "/api/v1/auth/signup"},
		{http.MethodPost, "/api/v1/auth/login"},
		{http.MethodPost, "/api/v1/auth/logout"},
		{http.MethodGet, "/api/v1/auth/me"},
		{http.MethodPatch, "/api/v1/auth/me"},
	}

	t.Run("non-nil AuthHandler registers routes", func(t *testing.T) {
		mux := newMux(s, authH, nil, nil, nil, testLogger())
		for _, r := range routes {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
			if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
				t.Errorf("%s %s status = %d, want route registered", r.method, r.path, rec.Code)
			}
		}
	})

	t.Run("nil AuthHandler leaves routes unregistered", func(t *testing.T) {
		mux := newMux(s, nil, nil, nil, nil, testLogger())
		for _, r := range routes {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s status = %d, want 404", r.method, r.path, rec.Code)
			}
		}
	})
}

type staticGitHubSession string

func (s staticGitHubSession) SessionLogin(_ *http.Request) (string, bool) {
	if s == "" {
		return "", false
	}
	return string(s), true
}

func TestNewMuxRepoRoutesAndSQLiteEndToEnd(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "repos-e2e.db")
	s, err := sqlite.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/repo-pages"},
		{http.MethodPost, "/api/v1/repo-pages"},
		{http.MethodGet, "/api/v1/workspace/repos"},
		{http.MethodPut, "/api/v1/workspace/repos/org/repo"},
		{http.MethodDelete, "/api/v1/workspace/repos/org/repo"},
	}

	t.Run("non-nil RepoHandler without active GitHubAuth returns 401 on all routes", func(t *testing.T) {
		var nilGH *api.GitHubAuth
		for _, tc := range []struct {
			name     string
			sessions api.GitHubSessionResolver
		}{
			{name: "typed_nil_github_auth", sessions: nilGH},
			{name: "untyped_nil_resolver", sessions: nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				repoH := api.NewRepoHandler(s, tc.sessions, testLogger())
				mux := newMux(s, nil, nil, repoH, nil, testLogger())

				for _, r := range routes {
					rec := httptest.NewRecorder()
					mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
					if rec.Code != http.StatusUnauthorized {
						t.Errorf("%s %s status = %d, want 401", r.method, r.path, rec.Code)
					}
				}
			})
		}
	})

	t.Run("nil RepoHandler leaves routes unregistered", func(t *testing.T) {
		mux := newMux(s, nil, nil, nil, nil, testLogger())
		for _, r := range routes {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s status = %d, want 404", r.method, r.path, rec.Code)
			}
		}
	})

	t.Run("end-to-end repo page and workspace flow against real SQLite", func(t *testing.T) {
		repoH := api.NewRepoHandler(s, staticGitHubSession("alice"), testLogger())
		mux := newMux(s, nil, nil, repoH, nil, testLogger())

		// Create repo page
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(
			http.MethodPost,
			"/api/v1/repo-pages",
			strings.NewReader(`{"id":"PNU-IoT-Term/Frontend","emoji":"🖥️","description":"프론트","env":["React 18","Vite"]}`),
		))
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/v1/repo-pages status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
		}
		var created domain.RepoPage
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatalf("unmarshal created repo page: %v", err)
		}
		if created.ID != "PNU-IoT-Term/Frontend" || created.Emoji != "🖥️" || created.Description != "프론트" || !slices.Equal(created.Env, []string{"React 18", "Vite"}) {
			t.Fatalf("unexpected created repo page: %+v", created)
		}

		// Add to workspace
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/workspace/repos/PNU-IoT-Term/Frontend", nil))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("PUT workspace status = %d, want 204", rec.Code)
		}

		// List workspace and verify round-tripped fields
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/workspace/repos", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET workspace status = %d, want 200", rec.Code)
		}
		var ws []domain.RepoPage
		if err := json.Unmarshal(rec.Body.Bytes(), &ws); err != nil {
			t.Fatalf("unmarshal workspace: %v", err)
		}
		if len(ws) != 1 || ws[0].ID != "PNU-IoT-Term/Frontend" || ws[0].Emoji != "🖥️" || ws[0].Description != "프론트" || !slices.Equal(ws[0].Env, []string{"React 18", "Vite"}) {
			t.Fatalf("workspace = %+v, want round-tripped Frontend page", ws)
		}

		// Remove from workspace empties workspace while keeping shared page
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/workspace/repos/PNU-IoT-Term/Frontend", nil))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE workspace status = %d, want 204", rec.Code)
		}

		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/workspace/repos", nil))
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("GET workspace after delete status=%d body=%q, want 200 []", rec.Code, rec.Body.String())
		}

		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/repo-pages", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET repo-pages status = %d, want 200", rec.Code)
		}
		var pages []domain.RepoPage
		if err := json.Unmarshal(rec.Body.Bytes(), &pages); err != nil {
			t.Fatalf("unmarshal repo-pages: %v", err)
		}
		if len(pages) != 1 || pages[0].ID != "PNU-IoT-Term/Frontend" {
			t.Fatalf("repo-pages after workspace delete = %+v, want 1 page", pages)
		}
	})
}

func TestSeedAdminIdempotentAndLoginWorks(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "admin.db")
	s, err := sqlite.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	hasher, err := auth.NewPasswordHasher(auth.MinPBKDF2Iterations)
	if err != nil {
		t.Fatalf("NewPasswordHasher: %v", err)
	}
	jwtCodec, err := auth.NewHS256([]byte(testJWTSecret), auth.DefaultTokenTTL)
	if err != nil {
		t.Fatalf("NewHS256: %v", err)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))

	if err := seedAdmin(t.Context(), s, hasher, "admin@example.com", "InitialAdmin1!", logger); err != nil {
		t.Fatalf("first seedAdmin() failed: %v", err)
	}
	// Second startup with a different password must not overwrite the existing admin account.
	if err := seedAdmin(t.Context(), s, hasher, "admin@example.com", "AnotherAdmin2!", logger); err != nil {
		t.Fatalf("second seedAdmin() failed: %v", err)
	}
	if strings.Contains(logBuf.String(), "InitialAdmin1!") || strings.Contains(logBuf.String(), "AnotherAdmin2!") {
		t.Fatalf("seedAdmin logs leaked password: %s", logBuf.String())
	}

	mux := newMux(s, api.NewAuthHandler(s, jwtCodec, hasher, testLogger()), nil, nil, nil, testLogger())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"admin@example.com","password":"InitialAdmin1!"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("seeded admin login status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var got domain.User
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal login response: %v", err)
	}
	if got.Role != domain.RoleAdmin || got.Name != defaultAdminName {
		t.Fatalf("unexpected seeded admin: %+v", got)
	}

	recWrong := httptest.NewRecorder()
	mux.ServeHTTP(recWrong, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"admin@example.com","password":"AnotherAdmin2!"}`)))
	if recWrong.Code != http.StatusUnauthorized {
		t.Fatalf("second password login status = %d, want 401", recWrong.Code)
	}

	// Cancelled context fails fast without hashing.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := seedAdmin(canceledCtx, s, hasher, "admin2@example.com", "InitialAdmin1!", logger); !errors.Is(err, context.Canceled) {
		t.Fatalf("seedAdmin(canceled) error = %v, want context.Canceled", err)
	}
}

func TestNewMuxMetricsRoute(t *testing.T) {
	t.Run("non-nil Metrics registers GET /metrics", func(t *testing.T) {
		mux := newMux(testStore(t), nil, nil, nil, api.NewMetrics(), testLogger())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Fatalf("GET /metrics Content-Type = %q, want text/plain*", ct)
		}
		if !strings.Contains(rec.Body.String(), "go_goroutines ") {
			t.Fatal("GET /metrics missing go_goroutines")
		}

		postRec := httptest.NewRecorder()
		mux.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/metrics", nil))
		if postRec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST /metrics status = %d, want 405", postRec.Code)
		}
	})

	t.Run("nil Metrics leaves /metrics unregistered", func(t *testing.T) {
		mux := newMux(testStore(t), nil, nil, nil, nil, testLogger())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET /metrics status = %d, want 404", rec.Code)
		}
	})
}

func TestNewServerLogsRequestsAsJSON(t *testing.T) {
	var logBuf bytes.Buffer
	srv := newServer(testStore(t), nil, nil, nil, ":8080", slog.New(slog.NewJSONHandler(&logBuf, nil)))
	srv.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/documents", nil))

	var line map[string]any
	if err := json.Unmarshal(logBuf.Bytes(), &line); err != nil {
		t.Fatalf("request log is not one JSON line: %q: %v", logBuf.String(), err)
	}
	if line["path"] != "/api/v1/documents" || line["status"] != float64(http.StatusUnauthorized) {
		t.Errorf("unexpected request log: %v", line)
	}
}

func TestNewServerExposesAndRecordsMetrics(t *testing.T) {
	var logBuf bytes.Buffer
	srv := newServer(testStore(t), nil, nil, nil, ":8080", slog.New(slog.NewJSONHandler(&logBuf, nil)))

	// Normal API requests + probes + invalid method on /metrics.
	srv.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil))
	srv.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/documents", nil))
	srv.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	srv.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/readyz", nil))

	postMetricsRec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(postMetricsRec, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if postMetricsRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics status = %d, want 405", postMetricsRec.Code)
	}

	headMetricsRec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(headMetricsRec, httptest.NewRequest(http.MethodHead, "/metrics", nil))
	if headMetricsRec.Code != http.StatusOK {
		t.Fatalf("HEAD /metrics status = %d, want 200", headMetricsRec.Code)
	}
	if ct := headMetricsRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("HEAD /metrics Content-Type = %q, want text/plain*", ct)
	}
	if headMetricsRec.Body.Len() != 0 {
		t.Fatalf("HEAD /metrics body length = %d, want 0", headMetricsRec.Body.Len())
	}

	// First GET /metrics scrape; a second scrape verifies the first GET /metrics itself was not recorded.
	firstScrape := httptest.NewRecorder()
	srv.Handler.ServeHTTP(firstScrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if firstScrape.Code != http.StatusOK {
		t.Fatalf("first GET /metrics status = %d, want 200", firstScrape.Code)
	}

	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("GET /metrics Content-Type = %q, want text/plain*", ct)
	}

	lines := strings.Split(rec.Body.String(), "\n")
	for _, want := range []string{
		`http_server_request_duration_seconds_count{method="GET",route="GET /api/v1/tags",status="200"} 1`,
		`http_server_request_duration_seconds_count{method="GET",route="GET /api/v1/documents",status="401"} 1`,
		`http_server_request_duration_seconds_count{method="POST",route="unmatched",status="405"} 1`,
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("GET /metrics missing exact line %q", want)
		}
	}
	if !strings.Contains(rec.Body.String(), "\ngo_goroutines ") && !strings.HasPrefix(rec.Body.String(), "go_goroutines ") {
		t.Error("GET /metrics missing go_goroutines runtime metric")
	}
	for _, forbidden := range []string{"/healthz", "/readyz", `route="GET /metrics"`} {
		if strings.Contains(rec.Body.String(), forbidden) {
			t.Errorf("GET /metrics unexpectedly recorded quiet route %q", forbidden)
		}
	}

	// Only the 3 non-quiet requests (/api/v1/tags, /api/v1/documents, POST /metrics) should be logged.
	logLines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	wantLogs := []struct {
		method string
		path   string
		status float64
	}{
		{method: http.MethodGet, path: "/api/v1/tags", status: http.StatusOK},
		{method: http.MethodGet, path: "/api/v1/documents", status: http.StatusUnauthorized},
		{method: http.MethodPost, path: "/metrics", status: http.StatusMethodNotAllowed},
	}
	if len(logLines) != len(wantLogs) {
		t.Fatalf("logged %d lines, want %d:\n%s", len(logLines), len(wantLogs), logBuf.String())
	}
	for i, want := range wantLogs {
		var entry map[string]any
		if err := json.Unmarshal([]byte(logLines[i]), &entry); err != nil {
			t.Fatalf("log line %d invalid JSON %q: %v", i, logLines[i], err)
		}
		if entry["method"] != want.method || entry["path"] != want.path || entry["status"] != want.status {
			t.Errorf("log line %d = (%v, %v, %v), want (%s, %s, %.0f)",
				i, entry["method"], entry["path"], entry["status"], want.method, want.path, want.status)
		}
	}
}

func TestNewServerConfig(t *testing.T) {
	srv := newServer(testStore(t), nil, nil, nil, ":8080", testLogger())

	if srv.Addr != ":8080" {
		t.Errorf("Addr = %q, want %q", srv.Addr, ":8080")
	}
	if srv.Handler == nil {
		t.Error("Handler must not be nil")
	}
	if srv.ErrorLog == nil {
		t.Error("ErrorLog must not be nil")
	}
	if srv.ReadHeaderTimeout != readHeaderTimeout {
		t.Errorf("ReadHeaderTimeout = %v, want %v", srv.ReadHeaderTimeout, readHeaderTimeout)
	}
	if srv.ReadTimeout != readTimeout {
		t.Errorf("ReadTimeout = %v, want %v", srv.ReadTimeout, readTimeout)
	}
	if srv.WriteTimeout != writeTimeout {
		t.Errorf("WriteTimeout = %v, want %v", srv.WriteTimeout, writeTimeout)
	}
	if srv.IdleTimeout != idleTimeout {
		t.Errorf("IdleTimeout = %v, want %v", srv.IdleTimeout, idleTimeout)
	}
}

func TestServeGracefulShutdownClosesStore(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen error: %v", err)
	}

	logger := testLogger()
	srv := newServer(testStore(t), nil, nil, nil, ln.Addr().String(), logger)
	closer := &spyCloser{}

	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		serveErr = serve(ctx, srv, ln, closer, shutdownTimeout, logger)
	}()

	client := &http.Client{Timeout: 2 * time.Second}
	t.Cleanup(func() {
		cancel()
		client.CloseIdleConnections()
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Errorf("background serve goroutine did not exit")
		}
	})

	resp, err := client.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read response body failed: %v", readErr)
	}
	if closeErr != nil {
		t.Fatalf("close response body failed: %v", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if string(body) != healthzResponse {
		t.Fatalf("body = %q, want %q", string(body), healthzResponse)
	}

	client.CloseIdleConnections()
	cancel()

	select {
	case <-serveDone:
		if serveErr != nil {
			t.Fatalf("serve() returned unexpected error: %v", serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve() did not shut down within timeout")
	}

	if got := closer.count(); got != 1 {
		t.Fatalf("store.Close() called %d times, want 1", got)
	}
}

func TestServeGracefulShutdownOrdersDrainBeforeStoreClose(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen error: %v", err)
	}

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseSync sync.Once
	release := func() {
		releaseSync.Do(func() {
			close(releaseCh)
		})
	}

	var (
		eventsMu sync.Mutex
		events   []string
	)
	recordEvent := func(ev string) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	}

	closer := &spyCloser{
		onClose: func() {
			recordEvent("store_closed")
		},
	}

	logger := testLogger()
	srv := newServer(testStore(t), nil, nil, nil, ln.Addr().String(), logger)
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(startedCh)
		<-releaseCh
		recordEvent("handler_completed")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "completed")
	})

	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		serveErr = serve(ctx, srv, ln, closer, shutdownTimeout, logger)
	}()

	client := &http.Client{Timeout: 5 * time.Second}
	type clientResult struct {
		status int
		body   string
		err    error
	}
	resCh := make(chan clientResult, 1)
	go func() {
		resp, reqErr := client.Get("http://" + ln.Addr().String() + "/slow")
		if reqErr != nil {
			resCh <- clientResult{err: reqErr}
			return
		}
		body, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		resCh <- clientResult{
			status: resp.StatusCode,
			body:   string(body),
			err:    errors.Join(readErr, closeErr),
		}
	}()

	t.Cleanup(func() {
		release()
		cancel()
		client.CloseIdleConnections()
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Errorf("background serve goroutine did not exit")
		}
	})

	select {
	case <-startedCh:
	case res := <-resCh:
		t.Fatalf("in-flight request ended before reaching handler: %+v", res)
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not receive request within timeout")
	}

	// Trigger shutdown while the request is in flight.
	cancel()

	// Ensure neither server exit nor store.Close() happens before the in-flight handler completes.
	select {
	case <-serveDone:
		t.Fatalf("serve() exited prematurely while request was in flight: %v", serveErr)
	case <-time.After(50 * time.Millisecond):
	}
	if got := closer.count(); got != 0 {
		t.Fatalf("store.Close() called %d times while request still in flight, want 0", got)
	}

	// Release in-flight handler and verify ordering: handler_completed -> store_closed.
	release()

	select {
	case res := <-resCh:
		client.CloseIdleConnections()
		if res.err != nil {
			t.Fatalf("in-flight request failed during shutdown: %v", res.err)
		}
		if res.status != http.StatusOK || res.body != "completed" {
			t.Fatalf("in-flight response = (%d, %q), want (200, %q)", res.status, res.body, "completed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight request did not complete within timeout")
	}

	select {
	case <-serveDone:
		if serveErr != nil {
			t.Fatalf("serve() returned unexpected error: %v", serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve() did not exit after in-flight request completed")
	}

	eventsMu.Lock()
	gotEvents := slices.Clone(events)
	eventsMu.Unlock()

	wantEvents := []string{"handler_completed", "store_closed"}
	if !slices.Equal(gotEvents, wantEvents) {
		t.Fatalf("shutdown event order = %v, want %v", gotEvents, wantEvents)
	}
}

func TestServeForceClosesOnShutdownTimeoutAndClosesStore(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen error: %v", err)
	}

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseSync sync.Once
	release := func() {
		releaseSync.Do(func() {
			close(releaseCh)
		})
	}

	closer := &spyCloser{}
	logger := testLogger()
	srv := newServer(testStore(t), nil, nil, nil, ln.Addr().String(), logger)
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(startedCh)
		<-releaseCh
		w.WriteHeader(http.StatusOK)
	})

	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		serveErr = serve(ctx, srv, ln, closer, 30*time.Millisecond, logger)
	}()

	client := &http.Client{Timeout: 2 * time.Second}
	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		resp, reqErr := client.Get("http://" + ln.Addr().String() + "/hung")
		if reqErr == nil {
			_ = resp.Body.Close()
		}
	}()

	t.Cleanup(func() {
		release()
		cancel()
		client.CloseIdleConnections()
		<-reqDone
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Errorf("background serve goroutine did not exit")
		}
	})

	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not receive request within timeout")
	}

	// Cancel context while handler remains blocked beyond 30ms drainTimeout.
	cancel()

	select {
	case <-serveDone:
	case <-time.After(5 * time.Second):
		t.Fatal("serve() did not force-close after drain timeout")
	}

	if !errors.Is(serveErr, context.DeadlineExceeded) {
		t.Fatalf("serve() error = %v, want errors.Is(_, context.DeadlineExceeded)", serveErr)
	}
	if got := closer.count(); got != 1 {
		t.Fatalf("store.Close() called %d times, want 1", got)
	}
}

type failingListener struct {
	err error
}

func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (l failingListener) Close() error              { return nil }
func (l failingListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0} }

func TestServePropagatesServeAndCloseErrors(t *testing.T) {
	serveSentinel := errors.New("accept failed")
	closeSentinel := errors.New("close failed")
	logger := testLogger()
	srv := newServer(testStore(t), nil, nil, nil, "127.0.0.1:0", logger)
	closer := &spyCloser{err: closeSentinel}

	err := serve(context.Background(), srv, failingListener{err: serveSentinel}, closer, shutdownTimeout, logger)
	if !errors.Is(err, serveSentinel) {
		t.Fatalf("serve() error = %v, want errors.Is(_, %v)", err, serveSentinel)
	}
	if !errors.Is(err, closeSentinel) {
		t.Fatalf("serve() error = %v, want errors.Is(_, %v)", err, closeSentinel)
	}
	if got := closer.count(); got != 1 {
		t.Fatalf("store.Close() called %d times, want 1", got)
	}
}

func TestRunFailsFastOnInvalidConfigStoreAndListen(t *testing.T) {
	t.Run("missing JWT_SECRET fails fast", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		dbPath := filepath.Join(t.TempDir(), "postmortem.db")
		lookup := func(key string) (string, bool) {
			if key == "DB_PATH" {
				return dbPath, true
			}
			return "", false
		}
		err := run(ctx, lookup, testLogger())
		if err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
			t.Fatalf("run() error = %v, want JWT_SECRET error", err)
		}
	})

	t.Run("invalid PORT fails fast", func(t *testing.T) {
		lookup := func(key string) (string, bool) {
			switch key {
			case "PORT":
				return "invalid", true
			case "JWT_SECRET":
				return testJWTSecret, true
			default:
				return "", false
			}
		}
		err := run(context.Background(), lookup, testLogger())
		if err == nil || !strings.Contains(err.Error(), "PORT") {
			t.Fatalf("run() error = %v, want PORT validation error", err)
		}
	})

	t.Run("invalid DB_PATH fails fast", func(t *testing.T) {
		lookup := func(key string) (string, bool) {
			switch key {
			case "DB_PATH":
				return "/tmp/data/", true
			case "JWT_SECRET":
				return testJWTSecret, true
			default:
				return "", false
			}
		}
		err := run(context.Background(), lookup, testLogger())
		if err == nil || !strings.Contains(err.Error(), "DB_PATH") {
			t.Fatalf("run() error = %v, want DB_PATH validation error", err)
		}
	})

	t.Run("canceled context before sqlite open fails fast", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "postmortem.db")
		lookup := func(key string) (string, bool) {
			switch key {
			case "DB_PATH":
				return dbPath, true
			case "JWT_SECRET":
				return testJWTSecret, true
			default:
				return "", false
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := run(ctx, lookup, testLogger())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run() error = %v, want errors.Is(_, context.Canceled)", err)
		}
	})

	t.Run("occupied port fails listen and closes opened store cleanly", func(t *testing.T) {
		var lc net.ListenConfig
		occupied, err := lc.Listen(context.Background(), "tcp", ":0")
		if err != nil {
			t.Fatalf("occupy port failed: %v", err)
		}
		t.Cleanup(func() { _ = occupied.Close() })

		port := occupied.Addr().(*net.TCPAddr).Port
		dbPath := filepath.Join(t.TempDir(), "postmortem.db")
		lookup := func(key string) (string, bool) {
			switch key {
			case "PORT":
				return strconv.Itoa(port), true
			case "DB_PATH":
				return dbPath, true
			case "JWT_SECRET":
				return testJWTSecret, true
			default:
				return "", false
			}
		}

		err = run(context.Background(), lookup, testLogger())
		if err == nil || !strings.Contains(err.Error(), "listen on") {
			t.Fatalf("run() on occupied port error = %v, want listen error", err)
		}
	})
}
