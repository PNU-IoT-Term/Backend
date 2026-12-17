package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

// GitHubSessionResolver resolves the linked GitHub account login for an incoming request.
type GitHubSessionResolver interface {
	SessionLogin(r *http.Request) (string, bool)
}

var _ GitHubSessionResolver = (*GitHubAuth)(nil)

// RepoStore defines storage operations required by RepoHandler.
type RepoStore interface {
	ListRepoPages(ctx context.Context) ([]domain.RepoPage, error)
	CreateRepoPage(ctx context.Context, page domain.RepoPage) (domain.RepoPage, error)
	ListWorkspaceRepos(ctx context.Context, githubLogin string) ([]domain.RepoPage, error)
	AddWorkspaceRepo(ctx context.Context, githubLogin, repoID string) error
	RemoveWorkspaceRepo(ctx context.Context, githubLogin, repoID string) error
}

// RepoHandler serves shared repository page and per-user workspace endpoints.
type RepoHandler struct {
	store    RepoStore
	sessions GitHubSessionResolver
	logger   *slog.Logger
}

// NewRepoHandler constructs a RepoHandler.
func NewRepoHandler(store RepoStore, sessions GitHubSessionResolver, logger *slog.Logger) *RepoHandler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &RepoHandler{
		store:    store,
		sessions: sessions,
		logger:   logger,
	}
}

// Register mounts /api/v1/repo-pages and /api/v1/workspace/repos routes on mux.
func (h *RepoHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/repo-pages", h.listRepoPages)
	mux.HandleFunc("POST /api/v1/repo-pages", h.createRepoPage)
	mux.HandleFunc("GET /api/v1/workspace/repos", h.listWorkspaceRepos)
	mux.HandleFunc("PUT /api/v1/workspace/repos/{owner}/{name}", h.addWorkspaceRepo)
	mux.HandleFunc("DELETE /api/v1/workspace/repos/{owner}/{name}", h.removeWorkspaceRepo)
}

type createRepoPageRequest struct {
	ID          string   `json:"id"`
	Emoji       string   `json:"emoji"`
	Description string   `json:"description"`
	Env         []string `json:"env"`
}

func (h *RepoHandler) requireGitHubLogin(w http.ResponseWriter, r *http.Request) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	if h.sessions == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "github not linked"})
		return "", false
	}
	rawLogin, ok := h.sessions.SessionLogin(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "github not linked"})
		return "", false
	}
	login, err := domain.ParseGitHubLogin(rawLogin)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "github not linked"})
		return "", false
	}
	return login, true
}

func parseWorkspaceRepoID(r *http.Request) (string, error) {
	owner, err := domain.ParseRepoSegment(r.PathValue("owner"))
	if err != nil {
		return "", fmt.Errorf("invalid repository owner: %w", err)
	}
	name, err := domain.ParseRepoSegment(r.PathValue("name"))
	if err != nil {
		return "", fmt.Errorf("invalid repository name: %w", err)
	}
	return owner + "/" + name, nil
}

func (h *RepoHandler) listRepoPages(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireGitHubLogin(w, r); !ok {
		return
	}

	pages, err := h.store.ListRepoPages(r.Context())
	if err != nil {
		writeError(w, h.logger, err)
		return
	}
	if pages == nil {
		pages = []domain.RepoPage{}
	}
	writeJSON(w, http.StatusOK, pages)
}

func (h *RepoHandler) createRepoPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireGitHubLogin(w, r); !ok {
		return
	}

	var req createRepoPageRequest
	if err := decodeStrictJSON(w, r, &req); err != nil {
		writeError(w, h.logger, err)
		return
	}

	page, err := domain.NewRepoPage(req.ID, req.Emoji, req.Description, req.Env)
	if err != nil {
		writeError(w, h.logger, err)
		return
	}

	created, err := h.store.CreateRepoPage(r.Context(), page)
	if err != nil {
		if errors.Is(err, domain.ErrConflict) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "repo page already exists"})
			return
		}
		writeError(w, h.logger, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (h *RepoHandler) listWorkspaceRepos(w http.ResponseWriter, r *http.Request) {
	login, ok := h.requireGitHubLogin(w, r)
	if !ok {
		return
	}

	pages, err := h.store.ListWorkspaceRepos(r.Context(), login)
	if err != nil {
		writeError(w, h.logger, err)
		return
	}
	if pages == nil {
		pages = []domain.RepoPage{}
	}
	writeJSON(w, http.StatusOK, pages)
}

func (h *RepoHandler) addWorkspaceRepo(w http.ResponseWriter, r *http.Request) {
	login, ok := h.requireGitHubLogin(w, r)
	if !ok {
		return
	}

	repoID, err := parseWorkspaceRepoID(r)
	if err != nil {
		writeError(w, h.logger, err)
		return
	}

	if err := h.store.AddWorkspaceRepo(r.Context(), login, repoID); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "repo page not found"})
			return
		}
		writeError(w, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *RepoHandler) removeWorkspaceRepo(w http.ResponseWriter, r *http.Request) {
	login, ok := h.requireGitHubLogin(w, r)
	if !ok {
		return
	}

	repoID, err := parseWorkspaceRepoID(r)
	if err != nil {
		writeError(w, h.logger, err)
		return
	}

	if err := h.store.RemoveWorkspaceRepo(r.Context(), login, repoID); err != nil {
		writeError(w, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
