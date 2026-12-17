package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
	"github.com/PNU-IoT-Term/Backend/internal/store/sqlite"
)

func openTestUserStore(t *testing.T) *sqlite.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "users.db")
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

func TestUserStoreCreateAndGet(t *testing.T) {
	s := openTestUserStore(t)
	ctx := t.Context()

	created, err := s.CreateUser(ctx, domain.User{
		Email:        "  Alice@Example.COM ",
		Name:         "  Alice  ",
		Role:         domain.RoleMember,
		PasswordHash: "pbkdf2-sha256$10000$salt$key",
	})
	if err != nil {
		t.Fatalf("CreateUser() failed: %v", err)
	}
	if created.ID <= 0 {
		t.Fatalf("CreateUser() ID = %d, want > 0", created.ID)
	}
	if created.Email != "alice@example.com" {
		t.Errorf("Email = %q, want %q", created.Email, "alice@example.com")
	}
	if created.Name != "Alice" {
		t.Errorf("Name = %q, want %q", created.Name, "Alice")
	}
	if created.Role != domain.RoleMember {
		t.Errorf("Role = %q, want %q", created.Role, domain.RoleMember)
	}
	if created.Provider != domain.AuthProviderEmail {
		t.Errorf("Provider = %q, want %q", created.Provider, domain.AuthProviderEmail)
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Errorf("timestamps must be set: created=%v updated=%v", created.CreatedAt, created.UpdatedAt)
	}

	byID, err := s.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID() failed: %v", err)
	}
	if byID.Email != created.Email || byID.PasswordHash != created.PasswordHash {
		t.Fatalf("GetUserByID() mismatch: got %+v, want %+v", byID, created)
	}

	byEmail, err := s.GetUserByEmail(ctx, "ALICE@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail() failed: %v", err)
	}
	if byEmail.ID != created.ID {
		t.Fatalf("GetUserByEmail() ID = %d, want %d", byEmail.ID, created.ID)
	}
}

func TestUserStoreDuplicateEmailReturnsConflict(t *testing.T) {
	s := openTestUserStore(t)
	ctx := t.Context()

	u := domain.User{
		Email:        "dup@example.com",
		Name:         "First",
		Role:         domain.RoleMember,
		PasswordHash: "hash-1",
	}
	if _, err := s.CreateUser(ctx, u); err != nil {
		t.Fatalf("first CreateUser() failed: %v", err)
	}

	_, err := s.CreateUser(ctx, domain.User{
		Email:        "DUP@Example.com",
		Name:         "Second",
		Role:         domain.RoleMember,
		PasswordHash: "hash-2",
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate CreateUser() error = %v, want errors.Is(_, ErrConflict)", err)
	}
}

func TestUserStoreNotFoundAndValidation(t *testing.T) {
	s := openTestUserStore(t)
	ctx := t.Context()

	if _, err := s.GetUserByID(ctx, 999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUserByID(999) error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetUserByEmail(ctx, "missing@example.com"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetUserByEmail(missing) error = %v, want ErrNotFound", err)
	}
	if _, err := s.GetUserByEmail(ctx, "not-an-email"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("GetUserByEmail(invalid) error = %v, want ErrValidation", err)
	}
	if _, err := s.CreateUser(ctx, domain.User{Email: "bad", Name: "A", Role: domain.RoleMember, PasswordHash: "h"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("CreateUser(invalid email) error = %v, want ErrValidation", err)
	}
}

func TestUserStoreUpdateUserName(t *testing.T) {
	s := openTestUserStore(t)
	ctx := t.Context()

	created, err := s.CreateUser(ctx, domain.User{
		Email:        "rename@example.com",
		Name:         "Old Name",
		Role:         domain.RoleMember,
		PasswordHash: "hash-1",
	})
	if err != nil {
		t.Fatalf("CreateUser() failed: %v", err)
	}

	updated, err := s.UpdateUserName(ctx, created.ID, "  새 이름  ")
	if err != nil {
		t.Fatalf("UpdateUserName() failed: %v", err)
	}
	if updated.Name != "새 이름" {
		t.Errorf("Name = %q, want %q", updated.Name, "새 이름")
	}
	if updated.Email != created.Email || updated.Role != created.Role || updated.PasswordHash != created.PasswordHash {
		t.Errorf("immutable fields changed: got %+v, original %+v", updated, created)
	}
	if !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Errorf("CreatedAt changed: got %v, want %v", updated.CreatedAt, created.CreatedAt)
	}
	if updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Errorf("UpdatedAt moved backwards: got %v, original %v", updated.UpdatedAt, created.UpdatedAt)
	}

	if _, err := s.UpdateUserName(ctx, created.ID, ""); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("UpdateUserName(empty) error = %v, want ErrValidation", err)
	}
	if _, err := s.UpdateUserName(ctx, 9999, "Ghost"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("UpdateUserName(missing) error = %v, want ErrNotFound", err)
	}
}

func TestUserStoreEnsureAdminUserIdempotent(t *testing.T) {
	s := openTestUserStore(t)
	ctx := t.Context()

	created, err := s.EnsureAdminUser(ctx, "Admin@Example.com", "관리자", "hash-initial")
	if err != nil {
		t.Fatalf("first EnsureAdminUser() failed: %v", err)
	}
	if !created {
		t.Fatal("first EnsureAdminUser() created = false, want true")
	}

	createdAgain, err := s.EnsureAdminUser(ctx, "admin@example.com", "다른이름", "hash-different")
	if err != nil {
		t.Fatalf("second EnsureAdminUser() failed: %v", err)
	}
	if createdAgain {
		t.Fatal("second EnsureAdminUser() created = true, want false")
	}

	admin, err := s.GetUserByEmail(ctx, "admin@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail() failed: %v", err)
	}
	if admin.Role != domain.RoleAdmin {
		t.Errorf("Role = %q, want %q", admin.Role, domain.RoleAdmin)
	}
	if admin.Name != "관리자" || admin.PasswordHash != "hash-initial" {
		t.Errorf("existing admin was overwritten: got name=%q hash=%q", admin.Name, admin.PasswordHash)
	}

	if _, err := s.EnsureAdminUser(ctx, "invalid", "관리자", "hash"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("EnsureAdminUser(invalid email) error = %v, want ErrValidation", err)
	}

	// EnsureAdminUser must not overwrite an existing member with the same email.
	if _, err := s.CreateUser(ctx, domain.User{
		Email:        "member@example.com",
		Name:         "기존멤버",
		Role:         domain.RoleMember,
		PasswordHash: "member-hash",
	}); err != nil {
		t.Fatalf("CreateUser(member) failed: %v", err)
	}
	createdMember, err := s.EnsureAdminUser(ctx, "member@example.com", "덮어쓰기", "admin-hash")
	if err != nil {
		t.Fatalf("EnsureAdminUser(existing member) failed: %v", err)
	}
	if createdMember {
		t.Fatal("EnsureAdminUser(existing member) created = true, want false")
	}
	existingMember, err := s.GetUserByEmail(ctx, "member@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail(member) failed: %v", err)
	}
	if existingMember.Role != domain.RoleMember || existingMember.PasswordHash != "member-hash" {
		t.Fatalf("existing member was modified by EnsureAdminUser: %+v", existingMember)
	}
}

func TestUserStoreConcurrentDuplicateCreate(t *testing.T) {
	s := openTestUserStore(t)
	ctx := t.Context()

	const workers = 6
	results := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.CreateUser(ctx, domain.User{
				Email:        "race@example.com",
				Name:         "Race",
				Role:         domain.RoleMember,
				PasswordHash: "hash-race",
			})
			results <- err
		}()
	}
	wg.Wait()
	close(results)

	var successes, conflicts int
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, domain.ErrConflict):
			conflicts++
		default:
			t.Fatalf("unexpected error in concurrent CreateUser: %v", err)
		}
	}
	if successes != 1 || conflicts != workers-1 {
		t.Fatalf("concurrent CreateUser: successes=%d conflicts=%d, want 1 and %d", successes, conflicts, workers-1)
	}
}

func TestUserStoreCancelledContext(t *testing.T) {
	s := openTestUserStore(t)
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()

	if _, err := s.GetUserByID(ctx, 1); err == nil {
		t.Fatal("GetUserByID() with cancelled context expected error")
	}
	if _, err := s.CreateUser(ctx, domain.User{Email: "c@example.com", Name: "C", Role: domain.RoleMember, PasswordHash: "h"}); err == nil {
		t.Fatal("CreateUser() with cancelled context expected error")
	}
	if _, err := s.UpdateUserName(ctx, 1, "New"); err == nil {
		t.Fatal("UpdateUserName() with cancelled context expected error")
	}
	if _, err := s.EnsureAdminUser(ctx, "a@example.com", "Admin", "h"); err == nil {
		t.Fatal("EnsureAdminUser() with cancelled context expected error")
	}
}

func TestUserStoreEnsureGitHubUser(t *testing.T) {
	store := openTestUserStore(t)
	ctx := context.Background()

	first, err := store.EnsureGitHubUser(ctx, 583231, "octocat")
	if err != nil {
		t.Fatalf("first login: %v", err)
	}
	if first.Name != "octocat" || first.Role != domain.RoleMember || first.Provider != domain.AuthProviderGitHub {
		t.Errorf("created user = %+v, want member octocat with provider github", first)
	}

	// A profile rename and a GitHub login change must both keep pointing at the same account.
	if _, err := store.UpdateUserName(ctx, first.ID, "Mona"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	again, err := store.EnsureGitHubUser(ctx, 583231, "octocat-renamed")
	if err != nil {
		t.Fatalf("second login: %v", err)
	}
	if again.ID != first.ID || again.Name != "Mona" {
		t.Errorf("second login = %+v, want id %d with name Mona", again, first.ID)
	}

	// Another GitHub user who takes over the old login name must not get the account.
	other, err := store.EnsureGitHubUser(ctx, 999, "octocat")
	if err != nil {
		t.Fatalf("other user: %v", err)
	}
	if other.ID == first.ID {
		t.Error("different github id got the same account")
	}

	long, err := store.EnsureGitHubUser(ctx, 1000, strings.Repeat("a", 39))
	if err != nil || len(long.Name) != domain.MaxUserNameRunes {
		t.Errorf("39-character login: user = %+v, err = %v, want a %d-character name", long, err, domain.MaxUserNameRunes)
	}
	if _, err := store.EnsureGitHubUser(ctx, 0, "octocat"); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("missing github id: err = %v, want ErrValidation", err)
	}

	// Email signup and login can never reach a GitHub account.
	if _, err := domain.ParseEmail(first.Email); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("ParseEmail(%q) err = %v, want ErrValidation", first.Email, err)
	}
}
