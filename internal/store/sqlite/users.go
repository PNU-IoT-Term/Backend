package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

const (
	sqliteConstraintUniqueCode = 2067
)

// Compile-time assertion that *Store satisfies api.UserStore.
var _ api.UserStore = (*Store)(nil)

type sqliteErrorCoder interface {
	Code() int
}

func isUniqueConstraintError(err error) bool {
	var coded sqliteErrorCoder
	return errors.As(err, &coded) && coded.Code() == sqliteConstraintUniqueCode
}

// CreateUser persists a new user account and returns the created record.
func (s *Store) CreateUser(ctx context.Context, user domain.User) (domain.User, error) {
	validated, err := domain.NewUser(user.Email, user.Name, user.PasswordHash, user.Role)
	if err != nil {
		return domain.User{}, err
	}

	now := time.Now().UTC().Round(0)
	nowStr := now.Format(timestampLayout)

	res, err := s.db.ExecContext(
		ctx,
		`INSERT INTO users (email, name, password_hash, role, provider, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		validated.Email,
		validated.Name,
		validated.PasswordHash,
		string(validated.Role),
		validated.Provider,
		nowStr,
		nowStr,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return domain.User{}, fmt.Errorf("user email already exists: %w", domain.ErrConflict)
		}
		return domain.User{}, fmt.Errorf("insert user: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return domain.User{}, fmt.Errorf("read inserted user id: %w", err)
	}

	validated.ID = id
	validated.CreatedAt = now
	validated.UpdatedAt = now
	return validated, nil
}

// GetUserByEmail looks up a user by normalized email address.
func (s *Store) GetUserByEmail(ctx context.Context, email string) (domain.User, error) {
	parsedEmail, err := domain.ParseEmail(email)
	if err != nil {
		return domain.User{}, err
	}

	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, email, name, password_hash, role, provider, created_at, updated_at
		 FROM users
		 WHERE email = ?`,
		parsedEmail,
	)
	user, err := scanUser(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.User{}, fmt.Errorf("user not found: %w", domain.ErrNotFound)
		}
		return domain.User{}, fmt.Errorf("query user by email: %w", err)
	}
	return user, nil
}

// GetUserByID looks up a user by numeric ID.
func (s *Store) GetUserByID(ctx context.Context, id int64) (domain.User, error) {
	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, email, name, password_hash, role, provider, created_at, updated_at
		 FROM users
		 WHERE id = ?`,
		id,
	)
	user, err := scanUser(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.User{}, fmt.Errorf("user %d: %w", id, domain.ErrNotFound)
		}
		return domain.User{}, fmt.Errorf("query user %d: %w", id, err)
	}
	return user, nil
}

// UpdateUserName updates the display name of an existing user atomically.
func (s *Store) UpdateUserName(ctx context.Context, id int64, name string) (domain.User, error) {
	parsedName, err := domain.ParseUserName(name)
	if err != nil {
		return domain.User{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.User{}, fmt.Errorf("begin update user name transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC().Round(0)
	nowStr := now.Format(timestampLayout)

	res, err := tx.ExecContext(
		ctx,
		"UPDATE users SET name = ?, updated_at = ? WHERE id = ?",
		parsedName,
		nowStr,
		id,
	)
	if err != nil {
		return domain.User{}, fmt.Errorf("update user %d name: %w", id, err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return domain.User{}, fmt.Errorf("read updated user %d count: %w", id, err)
	}
	if affected == 0 {
		return domain.User{}, fmt.Errorf("user %d: %w", id, domain.ErrNotFound)
	}

	row := tx.QueryRowContext(
		ctx,
		`SELECT id, email, name, password_hash, role, provider, created_at, updated_at
		 FROM users
		 WHERE id = ?`,
		id,
	)
	user, err := scanUser(row)
	if err != nil {
		return domain.User{}, fmt.Errorf("reload user %d: %w", id, err)
	}

	if err := tx.Commit(); err != nil {
		return domain.User{}, fmt.Errorf("commit update user name transaction: %w", err)
	}
	return user, nil
}

// EnsureAdminUser seeds an initial admin account once if no user with email exists.
// It returns created=true when inserted, or created=false when an account already exists.
func (s *Store) EnsureAdminUser(ctx context.Context, email, name, passwordHash string) (bool, error) {
	validated, err := domain.NewUser(email, name, passwordHash, domain.RoleAdmin)
	if err != nil {
		return false, err
	}

	nowStr := time.Now().UTC().Round(0).Format(timestampLayout)
	res, err := s.db.ExecContext(
		ctx,
		`INSERT INTO users (email, name, password_hash, role, provider, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(email) DO NOTHING`,
		validated.Email,
		validated.Name,
		validated.PasswordHash,
		string(validated.Role),
		validated.Provider,
		nowStr,
		nowStr,
	)
	if err != nil {
		return false, fmt.Errorf("ensure admin user: %w", err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read ensured admin row count: %w", err)
	}
	return affected > 0, nil
}

// EnsureGitHubUser returns the account of a GitHub user, creating it on first login.
// An existing account is returned unchanged, so a renamed profile survives later logins.
func (s *Store) EnsureGitHubUser(ctx context.Context, githubID int64, login string) (domain.User, error) {
	validated, err := domain.NewGitHubUser(githubID, login)
	if err != nil {
		return domain.User{}, err
	}

	nowStr := time.Now().UTC().Round(0).Format(timestampLayout)
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO users (email, name, password_hash, role, provider, created_at, updated_at)
		 VALUES (?, ?, '', ?, ?, ?, ?)
		 ON CONFLICT(email) DO NOTHING`,
		validated.Email,
		validated.Name,
		string(validated.Role),
		validated.Provider,
		nowStr,
		nowStr,
	); err != nil {
		return domain.User{}, fmt.Errorf("ensure github user: %w", err)
	}

	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, email, name, password_hash, role, provider, created_at, updated_at
		 FROM users
		 WHERE email = ?`,
		validated.Email,
	)
	user, err := scanUser(row)
	if err != nil {
		return domain.User{}, fmt.Errorf("query github user: %w", err)
	}
	return user, nil
}

func scanUser(row *sql.Row) (domain.User, error) {
	var (
		user       domain.User
		roleRaw    string
		createdRaw string
		updatedRaw string
	)
	if err := row.Scan(
		&user.ID,
		&user.Email,
		&user.Name,
		&user.PasswordHash,
		&roleRaw,
		&user.Provider,
		&createdRaw,
		&updatedRaw,
	); err != nil {
		return domain.User{}, err
	}

	role, err := domain.ParseRole(roleRaw)
	if err != nil {
		// Break ErrValidation sentinel chain: corrupted stored role is an internal server error (500).
		return domain.User{}, fmt.Errorf("corrupted role in database for user %d: %v", user.ID, err)
	}
	createdAt, err := parseTimestamp(createdRaw)
	if err != nil {
		return domain.User{}, fmt.Errorf("parse created_at for user %d: %w", user.ID, err)
	}
	updatedAt, err := parseTimestamp(updatedRaw)
	if err != nil {
		return domain.User{}, fmt.Errorf("parse updated_at for user %d: %w", user.ID, err)
	}
	user.Role = role
	user.CreatedAt = createdAt
	user.UpdatedAt = updatedAt
	return user, nil
}
