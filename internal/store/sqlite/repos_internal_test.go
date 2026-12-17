package sqlite

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

func TestIsDuplicateKeyErrorMatchesOnlyPrimaryKeyAndUnique(t *testing.T) {
	t.Parallel()

	if !isDuplicateKeyError(fakeSQLiteCodeErr(sqliteConstraintPrimaryKeyCode)) {
		t.Fatal("expected SQLITE_CONSTRAINT_PRIMARYKEY (1555) to match")
	}
	if !isDuplicateKeyError(fakeSQLiteCodeErr(sqliteConstraintUniqueCode)) {
		t.Fatal("expected SQLITE_CONSTRAINT_UNIQUE (2067) to match")
	}
	for _, code := range []int{19, 275, 787, 1299} {
		if isDuplicateKeyError(fakeSQLiteCodeErr(code)) {
			t.Fatalf("did not expect sqlite error code %d to match duplicate key", code)
		}
	}
	if isDuplicateKeyError(errors.New("plain error")) {
		t.Fatal("did not expect plain error to match")
	}
}

func TestRepoStoreCascadeAndCorruptedRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "repos-internal.db")
	s, err := Open(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("Open() failed: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	ctx := t.Context()

	// 1. ON DELETE CASCADE: deleting repo_pages removes linked workspace_repos rows.
	if _, err := s.CreateRepoPage(ctx, domain.RepoPage{
		ID:          "PNU-IoT-Term/Cascade",
		Emoji:       "📦",
		Description: "cascade check",
	}); err != nil {
		t.Fatalf("CreateRepoPage() failed: %v", err)
	}
	if err := s.AddWorkspaceRepo(ctx, "alice", "PNU-IoT-Term/Cascade"); err != nil {
		t.Fatalf("AddWorkspaceRepo() failed: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM repo_pages WHERE id = ?`, "PNU-IoT-Term/Cascade"); err != nil {
		t.Fatalf("delete repo_pages failed: %v", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workspace_repos`).Scan(&count); err != nil {
		t.Fatalf("count workspace_repos failed: %v", err)
	}
	if count != 0 {
		t.Fatalf("workspace_repos count after repo_pages delete = %d, want 0 (ON DELETE CASCADE)", count)
	}

	// 2. Stored env_json = 'null' normalizes to non-nil empty slice.
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO repo_pages (id, owner, name, emoji, description, env_json, created_at)
		 VALUES ('org/null-env', 'org', 'null-env', '📦', 'desc', 'null', '2026-12-17T00:00:00.000000000Z')`,
	); err != nil {
		t.Fatalf("insert null-env row failed: %v", err)
	}
	pages, err := s.ListRepoPages(ctx)
	if err != nil {
		t.Fatalf("ListRepoPages(null-env) failed: %v", err)
	}
	if len(pages) != 1 || pages[0].Env == nil || len(pages[0].Env) != 0 {
		t.Fatalf("null-env row = %+v, want non-nil empty Env", pages)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM repo_pages`); err != nil {
		t.Fatalf("clear repo_pages failed: %v", err)
	}

	// 3. Corrupted env_json returns internal error (not ErrValidation).
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO repo_pages (id, owner, name, emoji, description, env_json, created_at)
		 VALUES ('org/bad-json', 'org', 'bad-json', '📦', 'desc', '{bad', '2026-12-17T00:00:00.000000000Z')`,
	); err != nil {
		t.Fatalf("insert bad-json row failed: %v", err)
	}
	_, err = s.ListRepoPages(ctx)
	if err == nil || errors.Is(err, domain.ErrValidation) {
		t.Fatalf("ListRepoPages(corrupted env_json) error = %v, want non-ErrValidation error", err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM repo_pages`); err != nil {
		t.Fatalf("clear repo_pages failed: %v", err)
	}

	// 4. Corrupted created_at returns internal error (not ErrValidation).
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO repo_pages (id, owner, name, emoji, description, env_json, created_at)
		 VALUES ('org/bad-ts', 'org', 'bad-ts', '📦', 'desc', '[]', 'not-a-timestamp')`,
	); err != nil {
		t.Fatalf("insert bad-ts row failed: %v", err)
	}
	_, err = s.ListRepoPages(ctx)
	if err == nil || errors.Is(err, domain.ErrValidation) {
		t.Fatalf("ListRepoPages(corrupted created_at) error = %v, want non-ErrValidation error", err)
	}
}
