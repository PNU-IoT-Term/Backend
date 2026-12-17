package domain

import (
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxEmailLength    = 254
	MaxUserNameRunes  = 20
	MinPasswordRunes  = 8
	MaxPasswordRunes  = 72
	AuthProviderEmail = "email"
	// AuthProviderGitHub marks accounts created by GitHub login; they have no password.
	AuthProviderGitHub = "github"
)

// Role represents a user's authorization role.
type Role string

const (
	RoleMember Role = "member"
	RoleAdmin  Role = "admin"
)

// User represents a registered platform account.
type User struct {
	ID           int64     `json:"id"`
	Email        string    `json:"email"`
	Name         string    `json:"name"`
	Role         Role      `json:"role"`
	Provider     string    `json:"provider"`
	PasswordHash string    `json:"-"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// LogValue redacts PasswordHash so User values can never leak secrets to slog.
func (u User) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int64("id", u.ID),
		slog.String("email", u.Email),
		slog.String("name", u.Name),
		slog.String("role", string(u.Role)),
		slog.String("provider", u.Provider),
	)
}

func hasDisallowedControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t'
	})
}

// ParseEmail normalizes and validates an email address.
func ParseEmail(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("email must be valid UTF-8: %w", ErrValidation)
	}
	if hasDisallowedControl(raw) {
		return "", fmt.Errorf("email must not contain control characters: %w", ErrValidation)
	}

	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("email must not be empty: %w", ErrValidation)
	}
	if strings.ContainsFunc(trimmed, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", fmt.Errorf("email must not contain whitespace or control characters: %w", ErrValidation)
	}

	normalized := strings.ToLower(trimmed)
	if len(normalized) > MaxEmailLength {
		return "", fmt.Errorf("email exceeds max length %d: %w", MaxEmailLength, ErrValidation)
	}

	local, host, ok := strings.Cut(normalized, "@")
	if !ok || local == "" || host == "" || strings.Contains(host, "@") {
		return "", fmt.Errorf("invalid email format: %w", ErrValidation)
	}
	if !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", fmt.Errorf("invalid email domain: %w", ErrValidation)
	}

	return normalized, nil
}

// ParseUserName trims and validates a user display name.
func ParseUserName(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("name must be valid UTF-8: %w", ErrValidation)
	}
	if hasDisallowedControl(raw) {
		return "", fmt.Errorf("name must not contain control characters: %w", ErrValidation)
	}

	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("name must not be empty: %w", ErrValidation)
	}
	if strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", fmt.Errorf("name must not contain control characters: %w", ErrValidation)
	}
	if utf8.RuneCountInString(trimmed) > MaxUserNameRunes {
		return "", fmt.Errorf("name exceeds max length %d: %w", MaxUserNameRunes, ErrValidation)
	}
	return trimmed, nil
}

// ValidatePassword enforces the password policy without echoing the input.
func ValidatePassword(raw string) error {
	if !utf8.ValidString(raw) {
		return fmt.Errorf("password must be valid UTF-8: %w", ErrValidation)
	}
	runeCount := utf8.RuneCountInString(raw)
	if runeCount < MinPasswordRunes || runeCount > MaxPasswordRunes {
		return fmt.Errorf("password length must be between %d and %d: %w", MinPasswordRunes, MaxPasswordRunes, ErrValidation)
	}

	var hasLetter, hasDigit bool
	for _, r := range raw {
		if unicode.IsControl(r) {
			return fmt.Errorf("password must not contain control characters: %w", ErrValidation)
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasLetter = true
		}
		if r >= '0' && r <= '9' {
			hasDigit = true
		}
	}
	if !hasLetter || !hasDigit {
		return fmt.Errorf("password must include at least one letter and one digit: %w", ErrValidation)
	}
	return nil
}

// ParseRole validates a user role value without echoing untrusted input.
func ParseRole(raw string) (Role, error) {
	switch Role(raw) {
	case RoleMember:
		return RoleMember, nil
	case RoleAdmin:
		return RoleAdmin, nil
	default:
		return "", fmt.Errorf("invalid role: %w", ErrValidation)
	}
}

// NewUser validates inputs and constructs a User ready for persistence.
func NewUser(email, name, passwordHash string, role Role) (User, error) {
	parsedEmail, err := ParseEmail(email)
	if err != nil {
		return User{}, err
	}
	parsedName, err := ParseUserName(name)
	if err != nil {
		return User{}, err
	}
	parsedRole, err := ParseRole(string(role))
	if err != nil {
		return User{}, err
	}
	if strings.TrimSpace(passwordHash) == "" {
		return User{}, fmt.Errorf("password hash must not be empty: %w", ErrValidation)
	}

	return User{
		Email:        parsedEmail,
		Name:         parsedName,
		Role:         parsedRole,
		Provider:     AuthProviderEmail,
		PasswordHash: passwordHash,
	}, nil
}

// NewGitHubUser constructs a member account for a GitHub login, keyed by the immutable GitHub user ID.
// Email holds "github:<id>": it is not a valid address, so no email signup or login can ever claim the account.
func NewGitHubUser(githubID int64, login string) (User, error) {
	if githubID <= 0 {
		return User{}, fmt.Errorf("github user id must be positive: %w", ErrValidation)
	}
	parsedLogin, err := ParseGitHubLogin(login)
	if err != nil {
		return User{}, err
	}
	return User{
		Email:    fmt.Sprintf("%s:%d", AuthProviderGitHub, githubID),
		Name:     parsedLogin[:min(len(parsedLogin), MaxUserNameRunes)], // logins are ASCII, up to 39 characters
		Role:     RoleMember,
		Provider: AuthProviderGitHub,
	}, nil
}
