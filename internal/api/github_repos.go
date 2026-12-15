package api

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"
)

// NOTE: only the 100 most recently updated entries are returned; follow the Link header if that is not enough.
const (
	githubReposPath  = "/user/repos?sort=updated&per_page=100"
	githubItemsQuery = "/issues?state=all&sort=updated&per_page=100"
)

// githubNamePattern matches the characters GitHub allows in owner and repository names.
var githubNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

type githubRepo struct {
	ID          string    `json:"id"` // owner/name
	Description string    `json:"description"`
	Language    string    `json:"language"`
	Private     bool      `json:"private"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type githubItem struct {
	Type      string    `json:"type"` // issue, pr
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	State     string    `json:"state"` // open, closed, merged (pr only)
	Author    string    `json:"author"`
	Labels    []string  `json:"labels"`
	Body      string    `json:"body"`
	URL       string    `json:"url"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// listRepos handles GET /api/v1/github/repos.
func (g *GitHubAuth) listRepos(w http.ResponseWriter, r *http.Request) {
	var raw []struct {
		FullName    string    `json:"full_name"`
		Description string    `json:"description"`
		Language    string    `json:"language"`
		Private     bool      `json:"private"`
		UpdatedAt   time.Time `json:"updated_at"`
	}
	if !g.fetch(w, r, githubReposPath, &raw) {
		return
	}

	repos := make([]githubRepo, 0, len(raw))
	for _, v := range raw {
		repos = append(repos, githubRepo{
			ID:          v.FullName,
			Description: v.Description,
			Language:    v.Language,
			Private:     v.Private,
			UpdatedAt:   v.UpdatedAt,
		})
	}
	writeJSON(w, http.StatusOK, repos)
}

// listItems handles GET /api/v1/github/repos/{owner}/{name}/items.
// GitHub's issues endpoint returns pull requests too, marked by a pull_request object.
func (g *GitHubAuth) listItems(w http.ResponseWriter, r *http.Request) {
	owner, name := r.PathValue("owner"), r.PathValue("name")
	for _, s := range []string{owner, name} {
		if s == "." || s == ".." || !githubNamePattern.MatchString(s) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid repository name"})
			return
		}
	}

	var raw []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		State  string `json:"state"`
		User   struct {
			Login string `json:"login"`
		} `json:"user"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Body        string    `json:"body"`
		HTMLURL     string    `json:"html_url"`
		UpdatedAt   time.Time `json:"updated_at"`
		PullRequest *struct {
			MergedAt *time.Time `json:"merged_at"`
		} `json:"pull_request"`
	}
	if !g.fetch(w, r, "/repos/"+owner+"/"+name+githubItemsQuery, &raw) {
		return
	}

	items := make([]githubItem, 0, len(raw))
	for _, v := range raw {
		item := githubItem{
			Type:      "issue",
			Number:    v.Number,
			Title:     v.Title,
			State:     v.State,
			Author:    v.User.Login,
			Labels:    make([]string, 0, len(v.Labels)),
			Body:      v.Body,
			URL:       v.HTMLURL,
			UpdatedAt: v.UpdatedAt,
		}
		if v.PullRequest != nil {
			item.Type = "pr"
			if v.PullRequest.MergedAt != nil {
				item.State = "merged"
			}
		}
		for _, l := range v.Labels {
			item.Labels = append(item.Labels, l.Name)
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, items)
}

// fetch decodes the GitHub API response for path into v using the session's token.
// On failure it writes the error response itself and returns false.
func (g *GitHubAuth) fetch(w http.ResponseWriter, r *http.Request, path string, v any) bool {
	s, ok := g.session(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "github not linked"})
		return false
	}
	err := g.getAPI(r.Context(), s.token, path, v)
	if err == nil {
		return true
	}

	var status githubStatusError
	errors.As(err, &status)
	switch status {
	case http.StatusUnauthorized: // token revoked on GitHub, so the session is useless
		g.endSession(w, r)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "github not linked"})
	case http.StatusNotFound:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	default:
		g.logger.Warn("github api request failed", slog.String("error", err.Error()))
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "github request failed"})
	}
	return false
}
