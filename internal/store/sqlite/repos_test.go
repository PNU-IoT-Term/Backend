package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
	"github.com/PNU-IoT-Term/Backend/internal/store/sqlite"
)

func openTestRepoStore(t *testing.T) *sqlite.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "repos.db")
	s, err := sqlite.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open() failed: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("store.Close() failed: %v", err)
		}
	})
	return s
}

func TestRepoStoreEmptyListsReturnNonNilSlices(t *testing.T) {
	s := openTestRepoStore(t)
	ctx := t.Context()

	pages, err := s.ListRepoPages(ctx)
	if err != nil {
		t.Fatalf("ListRepoPages() failed: %v", err)
	}
	if pages == nil || len(pages) != 0 {
		t.Fatalf("ListRepoPages() = %#v, want non-nil empty slice", pages)
	}

	ws, err := s.ListWorkspaceRepos(ctx, "octocat")
	if err != nil {
		t.Fatalf("ListWorkspaceRepos() failed: %v", err)
	}
	if ws == nil || len(ws) != 0 {
		t.Fatalf("ListWorkspaceRepos() = %#v, want non-nil empty slice", ws)
	}
}

func TestRepoStoreCreateAndListRepoPages(t *testing.T) {
	s := openTestRepoStore(t)
	ctx := t.Context()

	first, err := s.CreateRepoPage(ctx, domain.RepoPage{
		ID:          "PNU-IoT-Term/Frontend",
		Emoji:       " 🖥️ ",
		Description: "  DevLedger React 프론트엔드  ",
		Env:         []string{" React 18 ", "Vite", "react 18"},
	})
	if err != nil {
		t.Fatalf("CreateRepoPage(first) failed: %v", err)
	}
	if first.ID != "PNU-IoT-Term/Frontend" || first.Owner != "PNU-IoT-Term" || first.Name != "Frontend" {
		t.Fatalf("unexpected identity fields: %+v", first)
	}
	if first.Emoji != "🖥️" || first.Description != "DevLedger React 프론트엔드" {
		t.Fatalf("unexpected metadata fields: %+v", first)
	}
	if !slices.Equal(first.Env, []string{"React 18", "Vite"}) {
		t.Fatalf("first.Env = %v, want [React 18 Vite]", first.Env)
	}
	if first.CreatedAt.IsZero() {
		t.Fatal("first.CreatedAt is zero")
	}

	second, err := s.CreateRepoPage(ctx, domain.RepoPage{
		ID:          "PNU-IoT-Term/Backend",
		Emoji:       "📦",
		Description: "Go 백엔드",
		Env:         nil,
	})
	if err != nil {
		t.Fatalf("CreateRepoPage(second) failed: %v", err)
	}
	if second.Env == nil || len(second.Env) != 0 {
		t.Fatalf("second.Env = %#v, want non-nil empty slice", second.Env)
	}

	pages, err := s.ListRepoPages(ctx)
	if err != nil {
		t.Fatalf("ListRepoPages() failed: %v", err)
	}
	if len(pages) != 2 {
		t.Fatalf("len(pages) = %d, want 2", len(pages))
	}
	if pages[0].ID != first.ID || pages[1].ID != second.ID {
		t.Fatalf("ListRepoPages order = [%s, %s], want [%s, %s]", pages[0].ID, pages[1].ID, first.ID, second.ID)
	}
	if pages[1].Env == nil {
		t.Fatal("reloaded empty Env must be non-nil slice")
	}
}

func TestRepoStoreCreateDuplicateReturnsConflict(t *testing.T) {
	s := openTestRepoStore(t)
	ctx := t.Context()

	_, err := s.CreateRepoPage(ctx, domain.RepoPage{
		ID:          "PNU-IoT-Term/Frontend",
		Emoji:       "🖥️",
		Description: "프론트엔드",
	})
	if err != nil {
		t.Fatalf("CreateRepoPage() failed: %v", err)
	}

	for _, dupID := range []string{"PNU-IoT-Term/Frontend", "pnu-iot-term/frontend"} {
		_, err := s.CreateRepoPage(ctx, domain.RepoPage{
			ID:          dupID,
			Emoji:       "📦",
			Description: "중복 생성",
		})
		if !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("CreateRepoPage(%q) error = %v, want ErrConflict", dupID, err)
		}
	}
}

func TestRepoStoreCreateInvalidReturnsValidation(t *testing.T) {
	s := openTestRepoStore(t)
	ctx := t.Context()

	_, err := s.CreateRepoPage(ctx, domain.RepoPage{
		ID:          "invalid-id",
		Emoji:       "📦",
		Description: "desc",
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("CreateRepoPage(invalid) error = %v, want ErrValidation", err)
	}
}

func TestRepoStoreWorkspaceAddListRemove(t *testing.T) {
	s := openTestRepoStore(t)
	ctx := t.Context()

	p1, err := s.CreateRepoPage(ctx, domain.RepoPage{
		ID:          "PNU-IoT-Term/Frontend",
		Emoji:       "🖥️",
		Description: "프론트",
		Env:         []string{"React 18"},
	})
	if err != nil {
		t.Fatalf("CreateRepoPage(p1) failed: %v", err)
	}
	p2, err := s.CreateRepoPage(ctx, domain.RepoPage{
		ID:          "PNU-IoT-Term/Backend",
		Emoji:       "📦",
		Description: "백엔드",
		Env:         []string{"Go 1.24"},
	})
	if err != nil {
		t.Fatalf("CreateRepoPage(p2) failed: %v", err)
	}

	// Add in order: p2 then p1 (using mixed case on repo ID and login).
	if err := s.AddWorkspaceRepo(ctx, "Alice", "pnu-iot-term/backend"); err != nil {
		t.Fatalf("AddWorkspaceRepo(p2) failed: %v", err)
	}
	if err := s.AddWorkspaceRepo(ctx, "alice", p1.ID); err != nil {
		t.Fatalf("AddWorkspaceRepo(p1) failed: %v", err)
	}
	// Idempotent re-add must succeed and preserve original insertion order.
	if err := s.AddWorkspaceRepo(ctx, "ALICE", p2.ID); err != nil {
		t.Fatalf("idempotent AddWorkspaceRepo(p2) failed: %v", err)
	}
	// Separate user workspace stays isolated.
	if err := s.AddWorkspaceRepo(ctx, "bob", p1.ID); err != nil {
		t.Fatalf("AddWorkspaceRepo(bob, p1) failed: %v", err)
	}

	aliceRepos, err := s.ListWorkspaceRepos(ctx, "ALICE")
	if err != nil {
		t.Fatalf("ListWorkspaceRepos(alice) failed: %v", err)
	}
	if len(aliceRepos) != 2 {
		t.Fatalf("len(aliceRepos) = %d, want 2", len(aliceRepos))
	}
	if aliceRepos[0].ID != p2.ID || aliceRepos[1].ID != p1.ID {
		t.Fatalf("aliceRepos order = [%s, %s], want [%s, %s]", aliceRepos[0].ID, aliceRepos[1].ID, p2.ID, p1.ID)
	}

	// Removing p1 from alice's workspace keeps shared page and bob's workspace intact.
	if err := s.RemoveWorkspaceRepo(ctx, "alice", "pnu-iot-term/frontend"); err != nil {
		t.Fatalf("RemoveWorkspaceRepo(alice, p1) failed: %v", err)
	}
	// Idempotent remove on already-removed or missing repo succeeds.
	if err := s.RemoveWorkspaceRepo(ctx, "alice", "pnu-iot-term/frontend"); err != nil {
		t.Fatalf("idempotent RemoveWorkspaceRepo failed: %v", err)
	}
	if err := s.RemoveWorkspaceRepo(ctx, "alice", "nonexistent/repo"); err != nil {
		t.Fatalf("RemoveWorkspaceRepo(nonexistent) failed: %v", err)
	}

	aliceAfter, err := s.ListWorkspaceRepos(ctx, "alice")
	if err != nil {
		t.Fatalf("ListWorkspaceRepos(alice after) failed: %v", err)
	}
	if len(aliceAfter) != 1 || aliceAfter[0].ID != p2.ID {
		t.Fatalf("aliceAfter = %+v, want only %s", aliceAfter, p2.ID)
	}

	bobRepos, err := s.ListWorkspaceRepos(ctx, "bob")
	if err != nil {
		t.Fatalf("ListWorkspaceRepos(bob) failed: %v", err)
	}
	if len(bobRepos) != 1 || bobRepos[0].ID != p1.ID {
		t.Fatalf("bobRepos = %+v, want only %s", bobRepos, p1.ID)
	}

	allPages, err := s.ListRepoPages(ctx)
	if err != nil {
		t.Fatalf("ListRepoPages() after workspace remove failed: %v", err)
	}
	if len(allPages) != 2 {
		t.Fatalf("len(allPages) = %d, want 2 (shared repo pages must remain)", len(allPages))
	}
}

func TestRepoStoreAddWorkspaceMissingPageReturnsNotFound(t *testing.T) {
	s := openTestRepoStore(t)
	ctx := t.Context()

	err := s.AddWorkspaceRepo(ctx, "alice", "PNU-IoT-Term/Missing")
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("AddWorkspaceRepo(missing) error = %v, want ErrNotFound", err)
	}
}

func TestRepoStoreWorkspaceInvalidInputsReturnValidation(t *testing.T) {
	s := openTestRepoStore(t)
	ctx := t.Context()

	if _, err := s.ListWorkspaceRepos(ctx, "bad/login"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("ListWorkspaceRepos(bad login) error = %v, want ErrValidation", err)
	}
	if err := s.AddWorkspaceRepo(ctx, "bad/login", "org/repo"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("AddWorkspaceRepo(bad login) error = %v, want ErrValidation", err)
	}
	if err := s.AddWorkspaceRepo(ctx, "alice", "bad-repo"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("AddWorkspaceRepo(bad repo) error = %v, want ErrValidation", err)
	}
	if err := s.RemoveWorkspaceRepo(ctx, "bad/login", "org/repo"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("RemoveWorkspaceRepo(bad login) error = %v, want ErrValidation", err)
	}
	if err := s.RemoveWorkspaceRepo(ctx, "alice", "bad-repo"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("RemoveWorkspaceRepo(bad repo) error = %v, want ErrValidation", err)
	}
}

func TestRepoStoreCancelledContext(t *testing.T) {
	s := openTestRepoStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := s.ListRepoPages(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListRepoPages(canceled) error = %v, want context.Canceled", err)
	}
	if _, err := s.CreateRepoPage(ctx, domain.RepoPage{
		ID:          "org/repo",
		Emoji:       "📦",
		Description: "desc",
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("CreateRepoPage(canceled) error = %v, want context.Canceled", err)
	}
	if _, err := s.ListWorkspaceRepos(ctx, "alice"); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListWorkspaceRepos(canceled) error = %v, want context.Canceled", err)
	}
	if err := s.AddWorkspaceRepo(ctx, "alice", "org/repo"); !errors.Is(err, context.Canceled) {
		t.Fatalf("AddWorkspaceRepo(canceled) error = %v, want context.Canceled", err)
	}
	if err := s.RemoveWorkspaceRepo(ctx, "alice", "org/repo"); !errors.Is(err, context.Canceled) {
		t.Fatalf("RemoveWorkspaceRepo(canceled) error = %v, want context.Canceled", err)
	}
}

func TestRepoStoreConcurrentWorkspaceOperations(t *testing.T) {
	s := openTestRepoStore(t)
	ctx := t.Context()

	// Concurrent duplicate CreateRepoPage: exactly 1 succeeds, others get ErrConflict.
	const workers = 8
	var createWG sync.WaitGroup
	createResults := make(chan error, workers)
	for range workers {
		createWG.Add(1)
		go func() {
			defer createWG.Done()
			_, err := s.CreateRepoPage(ctx, domain.RepoPage{
				ID:          "PNU-IoT-Term/Shared",
				Emoji:       "📦",
				Description: "동시성 테스트",
			})
			createResults <- err
		}()
	}
	createWG.Wait()
	close(createResults)

	var createdCount, conflictCount int
	for err := range createResults {
		switch {
		case err == nil:
			createdCount++
		case errors.Is(err, domain.ErrConflict):
			conflictCount++
		default:
			t.Fatalf("unexpected CreateRepoPage error: %v", err)
		}
	}
	if createdCount != 1 || conflictCount != workers-1 {
		t.Fatalf("concurrent CreateRepoPage: created=%d conflict=%d, want 1 and %d", createdCount, conflictCount, workers-1)
	}

	// Concurrent AddWorkspaceRepo across distinct users + repeated same user.
	var wg sync.WaitGroup
	errs := make(chan error, workers*2)
	for i := range workers {
		wg.Add(2)
		go func(n int) {
			defer wg.Done()
			login := "user-" + string(rune('a'+n))
			if err := s.AddWorkspaceRepo(ctx, login, "PNU-IoT-Term/Shared"); err != nil {
				errs <- err
				return
			}
			repos, err := s.ListWorkspaceRepos(ctx, login)
			if err != nil {
				errs <- err
				return
			}
			if len(repos) != 1 || repos[0].ID != "PNU-IoT-Term/Shared" {
				errs <- errors.New("unexpected workspace repos result")
			}
		}(i)
		go func() {
			defer wg.Done()
			if err := s.AddWorkspaceRepo(ctx, "same-user", "PNU-IoT-Term/Shared"); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent workspace op failed: %v", err)
	}

	sameUserRepos, err := s.ListWorkspaceRepos(ctx, "same-user")
	if err != nil {
		t.Fatalf("ListWorkspaceRepos(same-user) failed: %v", err)
	}
	if len(sameUserRepos) != 1 {
		t.Fatalf("same-user workspace len = %d, want 1", len(sameUserRepos))
	}
}
