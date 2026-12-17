package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/auth"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

const (
	// AuthCookieName is the HttpOnly JWT cookie shared across /api/v1, /api/logs, and /api/metrics.
	AuthCookieName   = "auth_token"
	authCookiePath   = "/api"
	authMaxBodyBytes = 64 * 1024

	// fallbackDummyHash is a valid PBKDF2-SHA256 hash format used when unknown emails are checked,
	// equalizing response timing without revealing account existence.
	fallbackDummyHash = "pbkdf2-sha256$200000$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

// UserStore defines storage operations required by AuthHandler.
type UserStore interface {
	CreateUser(ctx context.Context, user domain.User) (domain.User, error)
	GetUserByEmail(ctx context.Context, email string) (domain.User, error)
	GetUserByID(ctx context.Context, id int64) (domain.User, error)
	UpdateUserName(ctx context.Context, id int64, name string) (domain.User, error)
	EnsureGitHubUser(ctx context.Context, githubID int64, login string) (domain.User, error)
}

// TokenCodec signs and verifies authentication JWTs.
type TokenCodec interface {
	Sign(userID int64, role domain.Role) (string, error)
	Verify(token string) (auth.Claims, error)
	TTL() time.Duration
}

// PasswordCodec hashes and verifies user passwords.
type PasswordCodec interface {
	Hash(password string) (string, error)
	Verify(encodedHash, password string) bool
}

// AuthHandler serves cookie-based user authentication and profile endpoints.
type AuthHandler struct {
	users     UserStore
	tokens    TokenCodec
	password  PasswordCodec
	dummyHash string
	logger    *slog.Logger
}

// NewAuthHandler constructs an AuthHandler.
func NewAuthHandler(users UserStore, tokens TokenCodec, password PasswordCodec, logger *slog.Logger) *AuthHandler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	dummyHash := fallbackDummyHash
	if password != nil {
		if h, err := password.Hash("dummy-timing-guard-0"); err == nil {
			dummyHash = h
		}
	}
	return &AuthHandler{
		users:     users,
		tokens:    tokens,
		password:  password,
		dummyHash: dummyHash,
		logger:    logger,
	}
}

// Register mounts /api/v1/auth/* routes on mux.
func (h *AuthHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/auth/signup", h.signup)
	mux.HandleFunc("POST /api/v1/auth/login", h.login)
	mux.HandleFunc("POST /api/v1/auth/logout", h.logout)
	mux.HandleFunc("GET /api/v1/auth/me", h.me)
	mux.HandleFunc("PATCH /api/v1/auth/me", h.updateMe)
}

type signupRequest struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type updateMeRequest struct {
	Name string `json:"name"`
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, authMaxBodyBytes)

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return mapDecodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				return err
			}
		}
		return fmt.Errorf("unexpected trailing JSON data: %w", domain.ErrValidation)
	}
	return nil
}

func mapDecodeError(err error) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return err
	}
	var (
		syntaxErr *json.SyntaxError
		typeErr   *json.UnmarshalTypeError
	)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
		return fmt.Errorf("invalid JSON body: %w", domain.ErrValidation)
	}
	// DisallowUnknownFields returns a plain error ("json: unknown field ...").
	if err != nil && len(err.Error()) >= 5 && err.Error()[:5] == "json:" {
		return fmt.Errorf("invalid JSON body: %w", domain.ErrValidation)
	}
	return fmt.Errorf("read request body: %w", err)
}

func setAuthCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     AuthCookieName,
		Value:    value,
		Path:     authCookiePath,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *AuthHandler) issueSessionCookie(w http.ResponseWriter, user domain.User) error {
	tok, err := h.tokens.Sign(user.ID, user.Role)
	if err != nil {
		return fmt.Errorf("sign auth token: %w", err)
	}
	setAuthCookie(w, tok, int(h.tokens.TTL()/time.Second))
	return nil
}

// tokenFromRequest returns the JWT from "Authorization: Bearer <jwt>" or, without one, the auth cookie.
// An explicit Bearer token wins: a bad one is rejected instead of falling back to the cookie.
func tokenFromRequest(r *http.Request) string {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if strings.EqualFold(scheme, "Bearer") {
		return strings.TrimSpace(token)
	}
	if c, err := r.Cookie(AuthCookieName); err == nil {
		return c.Value
	}
	return ""
}

// RequireUser lets only requests with a valid JWT through. A nil AuthHandler rejects everything.
func (h *AuthHandler) RequireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if h != nil {
			if _, ok := h.authenticateUserID(r); ok {
				next.ServeHTTP(w, r)
				return
			}
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	})
}

func (h *AuthHandler) authenticateUserID(r *http.Request) (int64, bool) {
	claims, err := h.tokens.Verify(tokenFromRequest(r))
	if err != nil {
		return 0, false
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

func (h *AuthHandler) signup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req signupRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeError(w, h.logger, err)
		return
	}

	name, err := domain.ParseUserName(req.Name)
	if err != nil {
		writeError(w, h.logger, err)
		return
	}
	email, err := domain.ParseEmail(req.Email)
	if err != nil {
		writeError(w, h.logger, err)
		return
	}
	if err := domain.ValidatePassword(req.Password); err != nil {
		writeError(w, h.logger, err)
		return
	}

	pwHash, err := h.password.Hash(req.Password)
	if err != nil {
		writeError(w, h.logger, err)
		return
	}

	created, err := h.users.CreateUser(r.Context(), domain.User{
		Email:        email,
		Name:         name,
		Role:         domain.RoleMember,
		PasswordHash: pwHash,
	})
	if err != nil {
		writeError(w, h.logger, err)
		return
	}

	if err := h.issueSessionCookie(w, created); err != nil {
		writeError(w, h.logger, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (h *AuthHandler) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req loginRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeError(w, h.logger, err)
		return
	}

	email, err := domain.ParseEmail(req.Email)
	if err != nil || req.Password == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
		return
	}

	user, err := h.users.GetUserByEmail(r.Context(), email)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			_ = h.password.Verify(h.dummyHash, req.Password)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
			return
		}
		writeError(w, h.logger, err)
		return
	}

	if !h.password.Verify(user.PasswordHash, req.Password) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid email or password"})
		return
	}

	if err := h.issueSessionCookie(w, user); err != nil {
		writeError(w, h.logger, err)
		return
	}
	writeJSON(w, http.StatusOK, user)
}

func (h *AuthHandler) logout(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	setAuthCookie(w, "", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (h *AuthHandler) me(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	userID, ok := h.authenticateUserID(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	user, err := h.users.GetUserByID(r.Context(), userID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			setAuthCookie(w, "", -1)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		writeError(w, h.logger, err)
		return
	}
	writeJSON(w, http.StatusOK, user)
}

func (h *AuthHandler) updateMe(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	userID, ok := h.authenticateUserID(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}

	var req updateMeRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeError(w, h.logger, err)
		return
	}

	name, err := domain.ParseUserName(req.Name)
	if err != nil {
		writeError(w, h.logger, err)
		return
	}

	updated, err := h.users.UpdateUserName(r.Context(), userID, name)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			setAuthCookie(w, "", -1)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		writeError(w, h.logger, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}
