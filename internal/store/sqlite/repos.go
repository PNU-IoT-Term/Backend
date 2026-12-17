package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

const sqliteConstraintPrimaryKeyCode = 1555

// Compile-time assertion that *Store satisfies api.RepoStore.
var _ api.RepoStore = (*Store)(nil)

func isDuplicateKeyError(err error) bool {
	var coded sqliteErrorCoder
	if !errors.As(err, &coded) {
		return false
	}
	code := coded.Code()
	return code == sqliteConstraintPrimaryKeyCode || code == sqliteConstraintUniqueCode
}

// ListRepoPages returns all shared repository pages ordered by creation time ascending, then ID.
func (s *Store) ListRepoPages(ctx context.Context) ([]domain.RepoPage, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT id, owner, name, emoji, description, env_json, created_at
		 FROM repo_pages
		 ORDER BY created_at ASC, id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("query repo pages: %w", err)
	}
	return scanRepoPages(rows)
}

// CreateRepoPage persists a new shared repository page.
func (s *Store) CreateRepoPage(ctx context.Context, page domain.RepoPage) (domain.RepoPage, error) {
	validated, err := domain.NewRepoPage(page.ID, page.Emoji, page.Description, page.Env)
	if err != nil {
		return domain.RepoPage{}, err
	}

	envJSON, err := json.Marshal(validated.Env)
	if err != nil {
		return domain.RepoPage{}, fmt.Errorf("marshal repo page env: %w", err)
	}

	now := time.Now().UTC().Round(0)
	nowStr := now.Format(timestampLayout)

	_, err = s.db.ExecContext(
		ctx,
		`INSERT INTO repo_pages (id, owner, name, emoji, description, env_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		validated.ID,
		validated.Owner,
		validated.Name,
		validated.Emoji,
		validated.Description,
		string(envJSON),
		nowStr,
	)
	if err != nil {
		if isDuplicateKeyError(err) {
			return domain.RepoPage{}, fmt.Errorf("repo page already exists: %w", domain.ErrConflict)
		}
		return domain.RepoPage{}, fmt.Errorf("insert repo page: %w", err)
	}

	validated.CreatedAt = now
	return validated, nil
}

// ListWorkspaceRepos returns repository pages in the given GitHub user's workspace ordered by added time.
func (s *Store) ListWorkspaceRepos(ctx context.Context, githubLogin string) ([]domain.RepoPage, error) {
	login, err := domain.ParseGitHubLogin(githubLogin)
	if err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(
		ctx,
		`SELECT rp.id, rp.owner, rp.name, rp.emoji, rp.description, rp.env_json, rp.created_at
		 FROM workspace_repos wr
		 JOIN repo_pages rp ON rp.id = wr.repo_id
		 WHERE wr.github_login = ?
		 ORDER BY wr.added_at ASC, wr.repo_id ASC`,
		login,
	)
	if err != nil {
		return nil, fmt.Errorf("query workspace repos: %w", err)
	}
	return scanRepoPages(rows)
}

// AddWorkspaceRepo idempotently adds an existing repository page to a GitHub user's workspace.
func (s *Store) AddWorkspaceRepo(ctx context.Context, githubLogin, repoID string) error {
	login, err := domain.ParseGitHubLogin(githubLogin)
	if err != nil {
		return err
	}
	_, _, canonicalID, err := domain.ParseRepoID(repoID)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin add workspace repo transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var storedID string
	err = tx.QueryRowContext(
		ctx,
		`SELECT id FROM repo_pages WHERE id = ?`,
		canonicalID,
	).Scan(&storedID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("repo page: %w", domain.ErrNotFound)
		}
		return fmt.Errorf("lookup repo page: %w", err)
	}

	nowStr := time.Now().UTC().Round(0).Format(timestampLayout)
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO workspace_repos (github_login, repo_id, added_at)
		 VALUES (?, ?, ?)
		 ON CONFLICT(github_login, repo_id) DO NOTHING`,
		login,
		storedID,
		nowStr,
	); err != nil {
		return fmt.Errorf("insert workspace repo: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit add workspace repo transaction: %w", err)
	}
	return nil
}

// RemoveWorkspaceRepo idempotently removes a repository from a GitHub user's workspace
// while leaving the shared repository page intact.
func (s *Store) RemoveWorkspaceRepo(ctx context.Context, githubLogin, repoID string) error {
	login, err := domain.ParseGitHubLogin(githubLogin)
	if err != nil {
		return err
	}
	_, _, canonicalID, err := domain.ParseRepoID(repoID)
	if err != nil {
		return err
	}

	if _, err := s.db.ExecContext(
		ctx,
		`DELETE FROM workspace_repos WHERE github_login = ? AND repo_id = ?`,
		login,
		canonicalID,
	); err != nil {
		return fmt.Errorf("delete workspace repo: %w", err)
	}
	return nil
}

func scanRepoPages(rows *sql.Rows) ([]domain.RepoPage, error) {
	defer func() { _ = rows.Close() }()

	pages := []domain.RepoPage{}
	for rows.Next() {
		var (
			page       domain.RepoPage
			envRaw     string
			createdRaw string
		)
		if err := rows.Scan(
			&page.ID,
			&page.Owner,
			&page.Name,
			&page.Emoji,
			&page.Description,
			&envRaw,
			&createdRaw,
		); err != nil {
			return nil, fmt.Errorf("scan repo page: %w", err)
		}

		var env []string
		if err := json.Unmarshal([]byte(envRaw), &env); err != nil {
			return nil, fmt.Errorf("corrupted env_json for repo page %q: %w", page.ID, err)
		}
		if env == nil {
			env = []string{}
		}
		createdAt, err := parseTimestamp(createdRaw)
		if err != nil {
			return nil, fmt.Errorf("parse created_at for repo page %q: %w", page.ID, err)
		}
		page.Env = env
		page.CreatedAt = createdAt
		pages = append(pages, page)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate repo pages: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close repo pages rows: %w", err)
	}
	return pages, nil
}
