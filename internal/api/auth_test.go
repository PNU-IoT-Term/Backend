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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/auth"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

type fakeUserStore struct {
	mu        sync.Mutex
	nextID    int64
	byID      map[int64]domain.User
	byEmail   map[string]int64
	createErr error
	getErr    error
	updateErr error
}

func newFakeUserStore() *fakeUserStore {
	return &fakeUserStore{
		nextID:  1,
		byID:    map[int64]domain.User{},
		byEmail: map[string]int64{},
	}
}

func (f *fakeUserStore) CreateUser(_ context.Context, user domain.User) (domain.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return domain.User{}, f.createErr
	}
	u, err := domain.NewUser(user.Email, user.Name, user.PasswordHash, user.Role)
	if err != nil {
		return domain.User{}, err
	}
	if _, exists := f.byEmail[u.Email]; exists {
		return domain.User{}, fmt.Errorf("email %q: %w", u.Email, domain.ErrConflict)
	}
	now := time.Now().UTC().Round(0)
	u.ID = f.nextID
	f.nextID++
	u.CreatedAt = now
	u.UpdatedAt = now
	f.byID[u.ID] = u
	f.byEmail[u.Email] = u.ID
	return u, nil
}

func (f *fakeUserStore) GetUserByEmail(_ context.Context, email string) (domain.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return domain.User{}, f.getErr
	}
	parsed, err := domain.ParseEmail(email)
	if err != nil {
		return domain.User{}, err
	}
	id, ok := f.byEmail[parsed]
	if !ok {
		return domain.User{}, fmt.Errorf("user %q: %w", parsed, domain.ErrNotFound)
	}
	return f.byID[id], nil
}

func (f *fakeUserStore) GetUserByID(_ context.Context, id int64) (domain.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return domain.User{}, f.getErr
	}
	u, ok := f.byID[id]
	if !ok {
		return domain.User{}, fmt.Errorf("user %d: %w", id, domain.ErrNotFound)
	}
	return u, nil
}

func (f *fakeUserStore) UpdateUserName(_ context.Context, id int64, name string) (domain.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateErr != nil {
		return domain.User{}, f.updateErr
	}
	parsed, err := domain.ParseUserName(name)
	if err != nil {
		return domain.User{}, err
	}
	u, ok := f.byID[id]
	if !ok {
		return domain.User{}, fmt.Errorf("user %d: %w", id, domain.ErrNotFound)
	}
	u.Name = parsed
	u.UpdatedAt = time.Now().UTC().Round(0)
	f.byID[id] = u
	return u, nil
}

func (f *fakeUserStore) EnsureGitHubUser(context.Context, int64, string) (domain.User, error) {
	return domain.User{}, errors.New("not used by auth handler tests")
}

func newTestAuthMux(t *testing.T, store *fakeUserStore, nowFn func() time.Time) (*http.ServeMux, *auth.HS256, *auth.PasswordHasher, *bytes.Buffer) {
	t.Helper()
	secret := []byte("0123456789abcdef0123456789abcdef")
	jwtCodec, err := auth.NewHS256(secret, 24*time.Hour)
	if err != nil {
		t.Fatalf("NewHS256 failed: %v", err)
	}
	if nowFn != nil {
		jwtCodec = jwtCodec.WithClock(nowFn)
	}
	hasher, err := auth.NewPasswordHasher(auth.MinPBKDF2Iterations)
	if err != nil {
		t.Fatalf("NewPasswordHasher failed: %v", err)
	}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	mux := http.NewServeMux()
	api.NewAuthHandler(store, jwtCodec, hasher, logger).Register(mux)
	return mux, jwtCodec, hasher, &logBuf
}

func findCookie(t *testing.T, res *http.Response, name string) *http.Cookie {
	t.Helper()
	for _, c := range res.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func assertAuthCookieFlags(t *testing.T, c *http.Cookie) {
	t.Helper()
	if c == nil {
		t.Fatalf("expected %q cookie, got nil", api.AuthCookieName)
	}
	if c.Path != "/api" {
		t.Errorf("cookie Path = %q, want %q", c.Path, "/api")
	}
	if !c.HttpOnly {
		t.Error("cookie HttpOnly = false, want true")
	}
	if !c.Secure {
		t.Error("cookie Secure = false, want true")
	}
	if c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie SameSite = %v, want SameSiteLaxMode", c.SameSite)
	}
}

func TestAuthSignupFlow(t *testing.T) {
	store := newFakeUserStore()
	mux, jwtCodec, _, _ := newTestAuthMux(t, store, nil)

	t.Run("creates member and sets HttpOnly JWT cookie", func(t *testing.T) {
		body := `{"name":"홍길동","email":"Hong@Example.com","password":"Password1"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/signup", strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusCreated, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "Password1") || strings.Contains(rec.Body.String(), "pbkdf2") || strings.Contains(rec.Body.String(), `"token"`) {
			t.Fatalf("response must not expose password, hash, or raw token: %s", rec.Body.String())
		}

		var got domain.User
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		if got.ID <= 0 || got.Email != "hong@example.com" || got.Name != "홍길동" || got.Role != domain.RoleMember || got.Provider != domain.AuthProviderEmail {
			t.Fatalf("unexpected user response: %+v", got)
		}

		c := findCookie(t, rec.Result(), api.AuthCookieName)
		assertAuthCookieFlags(t, c)
		if c.MaxAge != int((24 * time.Hour).Seconds()) {
			t.Errorf("MaxAge = %d, want %d", c.MaxAge, int((24 * time.Hour).Seconds()))
		}
		claims, err := jwtCodec.Verify(c.Value)
		if err != nil {
			t.Fatalf("cookie JWT verify failed: %v", err)
		}
		if claims.Subject != fmt.Sprintf("%d", got.ID) || claims.Role != domain.RoleMember {
			t.Fatalf("unexpected JWT claims: %+v", claims)
		}
	})

	t.Run("duplicate email returns 409 conflict", func(t *testing.T) {
		body := `{"name":"중복","email":"hong@example.com","password":"Password1"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/signup", strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusConflict, rec.Body.String())
		}
	})

	t.Run("rejects unknown role field, trailing json, and invalid inputs", func(t *testing.T) {
		cases := []struct {
			name string
			body string
		}{
			{name: "role injection rejected", body: `{"name":"해커","email":"h@example.com","password":"Password1","role":"admin"}`},
			{name: "type mismatch does not leak struct name", body: `{"name":123,"email":"t@example.com","password":"Password1"}`},
			{name: "trailing json rejected", body: `{"name":"a","email":"a@example.com","password":"Password1"}{}`},
			{name: "weak password", body: `{"name":"약함","email":"w@example.com","password":"onlyletters"}`},
			{name: "invalid email", body: `{"name":"잘못됨","email":"not-email","password":"Password1"}`},
			{name: "empty name", body: `{"name":"   ","email":"e@example.com","password":"Password1"}`},
			{name: "malformed json", body: `{"name":`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/signup", strings.NewReader(tc.body))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
				}
				if strings.Contains(rec.Body.String(), "signupRequest") {
					t.Fatalf("400 response leaked internal struct name: %s", rec.Body.String())
				}
				if c := findCookie(t, rec.Result(), api.AuthCookieName); c != nil {
					t.Fatalf("failed signup must not set auth cookie")
				}
			})
		}
	})

	t.Run("oversized body returns 413 on primary and trailing decode", func(t *testing.T) {
		bigPad := strings.Repeat("a", 70*1024)
		cases := []struct {
			name   string
			method string
			path   string
			body   string
		}{
			{name: "signup single huge body", method: http.MethodPost, path: "/api/v1/auth/signup", body: `{"name":"` + bigPad + `","email":"x@example.com","password":"Password1"}`},
			{name: "signup huge trailing bytes after valid json", method: http.MethodPost, path: "/api/v1/auth/signup", body: `{"name":"a","email":"x@example.com","password":"Password1"}` + strings.Repeat(" ", 70*1024) + `{}`},
			{name: "login huge trailing bytes", method: http.MethodPost, path: "/api/v1/auth/login", body: `{"email":"x@example.com","password":"Password1"}` + strings.Repeat(" ", 70*1024) + `{}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if rec.Code != http.StatusRequestEntityTooLarge {
					t.Fatalf("status = %d, want 413; body=%s", rec.Code, rec.Body.String())
				}
			})
		}
	})

	t.Run("signup store error returns 500 without setting cookie", func(t *testing.T) {
		store.createErr = errors.New("db write failure internal-path")
		defer func() { store.createErr = nil }()

		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/signup", strings.NewReader(`{"name":"테스터","email":"err500@example.com","password":"Password1"}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "internal-path") {
			t.Fatalf("500 response leaked internal error: %s", rec.Body.String())
		}
		if findCookie(t, rec.Result(), api.AuthCookieName) != nil {
			t.Fatal("500 signup must not set auth cookie")
		}
	})
}

func TestAuthLoginMeUpdateLogoutFlow(t *testing.T) {
	store := newFakeUserStore()
	now := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	currentTime := now
	mux, jwtCodec, hasher, logBuf := newTestAuthMux(t, store, func() time.Time { return currentTime })

	pwHash, err := hasher.Hash("AdminPass1!")
	if err != nil {
		t.Fatalf("Hash failed: %v", err)
	}
	admin, err := store.CreateUser(t.Context(), domain.User{
		Email:        "admin@example.com",
		Name:         "관리자",
		Role:         domain.RoleAdmin,
		PasswordHash: pwHash,
	})
	if err != nil {
		t.Fatalf("seed admin failed: %v", err)
	}

	makeAuthCookie := func(t *testing.T, userID int64, role domain.Role) *http.Cookie {
		t.Helper()
		tok, err := jwtCodec.Sign(userID, role)
		if err != nil {
			t.Fatalf("Sign failed: %v", err)
		}
		return &http.Cookie{Name: api.AuthCookieName, Value: tok}
	}

	t.Run("admin login issues admin role JWT cookie with no-store header", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"ADMIN@example.com","password":"AdminPass1!"}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q, want %q", cc, "no-store")
		}
		if strings.Contains(rec.Body.String(), "AdminPass1!") || strings.Contains(rec.Body.String(), "pbkdf2") || strings.Contains(rec.Body.String(), `"token"`) {
			t.Fatalf("login response leaked sensitive data: %s", rec.Body.String())
		}
		c := findCookie(t, rec.Result(), api.AuthCookieName)
		assertAuthCookieFlags(t, c)
		if c.MaxAge != int((24 * time.Hour).Seconds()) {
			t.Errorf("MaxAge = %d, want %d", c.MaxAge, int((24 * time.Hour).Seconds()))
		}
		claims, err := jwtCodec.Verify(c.Value)
		if err != nil {
			t.Fatalf("Verify failed: %v", err)
		}
		if claims.Subject != fmt.Sprintf("%d", admin.ID) || claims.Role != domain.RoleAdmin {
			t.Fatalf("unexpected claims: %+v", claims)
		}
	})

	t.Run("GET /me forged cookie and 500 error without clearing cookie", func(t *testing.T) {
		reqForged := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		reqForged.AddCookie(&http.Cookie{Name: api.AuthCookieName, Value: "forged.jwt.value"})
		recForged := httptest.NewRecorder()
		mux.ServeHTTP(recForged, reqForged)
		if recForged.Code != http.StatusUnauthorized {
			t.Fatalf("forged cookie status = %d, want 401", recForged.Code)
		}

		store.getErr = errors.New("db timeout secret-me")
		defer func() { store.getErr = nil }()
		req500 := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		req500.AddCookie(makeAuthCookie(t, admin.ID, admin.Role))
		rec500 := httptest.NewRecorder()
		mux.ServeHTTP(rec500, req500)
		if rec500.Code != http.StatusInternalServerError {
			t.Fatalf("GET /me 500 status = %d, want 500", rec500.Code)
		}
		if strings.Contains(rec500.Body.String(), "secret-me") {
			t.Fatalf("GET /me 500 leaked internal error: %s", rec500.Body.String())
		}
		if findCookie(t, rec500.Result(), api.AuthCookieName) != nil {
			t.Fatal("GET /me 500 must not clear user cookie on transient DB error")
		}
	})

	t.Run("PATCH /me auth, validation, oversized body, deleted user, and 500", func(t *testing.T) {
		authCookie := makeAuthCookie(t, admin.ID, admin.Role)

		// Unauthenticated
		recNoAuth := httptest.NewRecorder()
		mux.ServeHTTP(recNoAuth, httptest.NewRequest(http.MethodPatch, "/api/v1/auth/me", strings.NewReader(`{"name":"x"}`)))
		if recNoAuth.Code != http.StatusUnauthorized {
			t.Fatalf("PATCH /me no auth status = %d, want 401", recNoAuth.Code)
		}

		// Forged cookie
		reqForged := httptest.NewRequest(http.MethodPatch, "/api/v1/auth/me", strings.NewReader(`{"name":"x"}`))
		reqForged.AddCookie(&http.Cookie{Name: api.AuthCookieName, Value: "bad.token.sig"})
		recForged := httptest.NewRecorder()
		mux.ServeHTTP(recForged, reqForged)
		if recForged.Code != http.StatusUnauthorized {
			t.Fatalf("PATCH /me forged status = %d, want 401", recForged.Code)
		}

		// Empty name
		reqEmpty := httptest.NewRequest(http.MethodPatch, "/api/v1/auth/me", strings.NewReader(`{"name":"   "}`))
		reqEmpty.AddCookie(authCookie)
		recEmpty := httptest.NewRecorder()
		mux.ServeHTTP(recEmpty, reqEmpty)
		if recEmpty.Code != http.StatusBadRequest {
			t.Fatalf("PATCH /me empty name status = %d, want 400", recEmpty.Code)
		}

		// Oversized body
		reqBig := httptest.NewRequest(http.MethodPatch, "/api/v1/auth/me", strings.NewReader(`{"name":"a"}`+strings.Repeat(" ", 70*1024)+`{}`))
		reqBig.AddCookie(authCookie)
		recBig := httptest.NewRecorder()
		mux.ServeHTTP(recBig, reqBig)
		if recBig.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("PATCH /me oversized status = %d, want 413", recBig.Code)
		}

		// Deleted user returns 401 and clears cookie
		reqGhost := httptest.NewRequest(http.MethodPatch, "/api/v1/auth/me", strings.NewReader(`{"name":"새이름"}`))
		reqGhost.AddCookie(makeAuthCookie(t, 99999, domain.RoleMember))
		recGhost := httptest.NewRecorder()
		mux.ServeHTTP(recGhost, reqGhost)
		if recGhost.Code != http.StatusUnauthorized {
			t.Fatalf("PATCH /me deleted user status = %d, want 401", recGhost.Code)
		}
		cleared := findCookie(t, recGhost.Result(), api.AuthCookieName)
		assertAuthCookieFlags(t, cleared)
		if cleared.MaxAge >= 0 {
			t.Fatalf("PATCH /me deleted user expected cleared cookie, got MaxAge=%d", cleared.MaxAge)
		}

		// Store 500 error masked
		store.updateErr = errors.New("sqlite readonly secret-update")
		defer func() { store.updateErr = nil }()
		req500 := httptest.NewRequest(http.MethodPatch, "/api/v1/auth/me", strings.NewReader(`{"name":"새이름"}`))
		req500.AddCookie(authCookie)
		rec500 := httptest.NewRecorder()
		mux.ServeHTTP(rec500, req500)
		if rec500.Code != http.StatusInternalServerError {
			t.Fatalf("PATCH /me 500 status = %d, want 500", rec500.Code)
		}
		if strings.Contains(rec500.Body.String(), "secret-update") {
			t.Fatalf("PATCH /me 500 leaked internal error: %s", rec500.Body.String())
		}
	})

	t.Run("wrong password and unknown email return identical 401", func(t *testing.T) {
		bodies := []string{
			`{"email":"admin@example.com","password":"WrongPassword1"}`,
			`{"email":"unknown@example.com","password":"WrongPassword1"}`,
		}
		var prevBody string
		for i, b := range bodies {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(b))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("case %d: status = %d, want 401", i, rec.Code)
			}
			if findCookie(t, rec.Result(), api.AuthCookieName) != nil {
				t.Fatalf("case %d: failed login must not set auth cookie", i)
			}
			if i == 0 {
				prevBody = rec.Body.String()
			} else if rec.Body.String() != prevBody {
				t.Fatalf("error body differs between wrong password and unknown email: %q vs %q", prevBody, rec.Body.String())
			}
		}
	})

	t.Run("GET /me returns current user and rejects missing, expired, or deleted user", func(t *testing.T) {
		authCookie := makeAuthCookie(t, admin.ID, admin.Role)

		// Unauthenticated
		recNoCookie := httptest.NewRecorder()
		mux.ServeHTTP(recNoCookie, httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil))
		if recNoCookie.Code != http.StatusUnauthorized {
			t.Fatalf("no cookie status = %d, want 401", recNoCookie.Code)
		}

		// Valid cookie
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		req.AddCookie(authCookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("valid cookie status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		var got domain.User
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("unmarshal /me: %v", err)
		}
		if got.ID != admin.ID || got.Role != domain.RoleAdmin {
			t.Fatalf("unexpected /me user: %+v", got)
		}

		// Expired cookie
		currentTime = now.Add(25 * time.Hour)
		reqExp := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		reqExp.AddCookie(authCookie)
		recExp := httptest.NewRecorder()
		mux.ServeHTTP(recExp, reqExp)
		if recExp.Code != http.StatusUnauthorized {
			t.Fatalf("expired cookie status = %d, want 401", recExp.Code)
		}
		currentTime = now

		// Valid JWT for deleted/missing user returns 401 and clears stale cookie
		staleCookie := makeAuthCookie(t, 99999, domain.RoleMember)
		reqGhost := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		reqGhost.AddCookie(staleCookie)
		recGhost := httptest.NewRecorder()
		mux.ServeHTTP(recGhost, reqGhost)
		if recGhost.Code != http.StatusUnauthorized {
			t.Fatalf("deleted user status = %d, want 401", recGhost.Code)
		}
		cleared := findCookie(t, recGhost.Result(), api.AuthCookieName)
		assertAuthCookieFlags(t, cleared)
		if cleared.MaxAge >= 0 {
			t.Fatalf("expected stale cookie cleared, got MaxAge=%d", cleared.MaxAge)
		}
	})

	t.Run("PATCH /me updates name and rejects unknown fields", func(t *testing.T) {
		authCookie := makeAuthCookie(t, admin.ID, admin.Role)

		req := httptest.NewRequest(http.MethodPatch, "/api/v1/auth/me", strings.NewReader(`{"name":"운영자"}`))
		req.AddCookie(authCookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH /me status = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		var got domain.User
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("unmarshal PATCH /me: %v", err)
		}
		if got.Name != "운영자" {
			t.Errorf("updated Name = %q, want %q", got.Name, "운영자")
		}

		reqBad := httptest.NewRequest(http.MethodPatch, "/api/v1/auth/me", strings.NewReader(`{"name":"x","role":"member"}`))
		reqBad.AddCookie(authCookie)
		recBad := httptest.NewRecorder()
		mux.ServeHTTP(recBad, reqBad)
		if recBad.Code != http.StatusBadRequest {
			t.Fatalf("PATCH /me unknown field status = %d, want 400", recBad.Code)
		}
	})

	t.Run("POST /logout clears auth cookie", func(t *testing.T) {
		authCookie := makeAuthCookie(t, admin.ID, admin.Role)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)
		req.AddCookie(authCookie)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("logout status = %d, want 204", rec.Code)
		}
		cleared := findCookie(t, rec.Result(), api.AuthCookieName)
		assertAuthCookieFlags(t, cleared)
		if cleared.MaxAge >= 0 || cleared.Value != "" {
			t.Fatalf("logout cookie not cleared: value=%q maxAge=%d", cleared.Value, cleared.MaxAge)
		}
	})

	t.Run("internal store error masks detail and logs error", func(t *testing.T) {
		store.getErr = errors.New("sqlite disk I/O secret-path")
		defer func() { store.getErr = nil }()

		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"admin@example.com","password":"AdminPass1!"}`))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret-path") {
			t.Fatalf("500 response leaked internal error: %s", rec.Body.String())
		}
		if !strings.Contains(logBuf.String(), "secret-path") {
			t.Fatalf("expected internal error logged via slog, got: %s", logBuf.String())
		}
	})
}

func TestRequireUser(t *testing.T) {
	jwtCodec, err := auth.NewHS256([]byte("0123456789abcdef0123456789abcdef"), time.Hour)
	if err != nil {
		t.Fatalf("NewHS256 failed: %v", err)
	}
	valid, err := jwtCodec.Sign(1, domain.RoleMember)
	if err != nil {
		t.Fatalf("Sign failed: %v", err)
	}
	expired, err := jwtCodec.WithClock(func() time.Time { return time.Now().Add(-2 * time.Hour) }).Sign(1, domain.RoleMember)
	if err != nil {
		t.Fatalf("Sign expired failed: %v", err)
	}
	authH := api.NewAuthHandler(newFakeUserStore(), jwtCodec, nil, nil)

	tests := []struct {
		name, header, cookie string
		authH                *api.AuthHandler
		want                 int
	}{
		{name: "no credentials", authH: authH, want: http.StatusUnauthorized},
		{name: "cookie", cookie: valid, authH: authH, want: http.StatusNoContent},
		{name: "bearer", header: "Bearer " + valid, authH: authH, want: http.StatusNoContent},
		{name: "bearer lowercase scheme", header: "bearer " + valid, authH: authH, want: http.StatusNoContent},
		{name: "expired cookie", cookie: expired, authH: authH, want: http.StatusUnauthorized},
		{name: "expired bearer", header: "Bearer " + expired, authH: authH, want: http.StatusUnauthorized},
		{name: "bad bearer does not fall back to cookie", header: "Bearer x.y.z", cookie: valid, authH: authH, want: http.StatusUnauthorized},
		{name: "other scheme uses cookie", header: "Basic abc", cookie: valid, authH: authH, want: http.StatusNoContent},
		{name: "nil handler fails closed", cookie: valid, authH: nil, want: http.StatusUnauthorized},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.authH.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: api.AuthCookieName, Value: tc.cookie})
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Errorf("status = %d, want %d (body: %s)", rec.Code, tc.want, rec.Body)
			}
		})
	}
}
