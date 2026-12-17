package domain_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

func TestErrConflictDistinct(t *testing.T) {
	if errors.Is(domain.ErrConflict, domain.ErrNotFound) {
		t.Fatal("ErrConflict must not match ErrNotFound")
	}
	if errors.Is(domain.ErrConflict, domain.ErrValidation) {
		t.Fatal("ErrConflict must not match ErrValidation")
	}
}

func TestParseEmail(t *testing.T) {
	maxLocal := strings.Repeat("a", 64)
	maxDomain := strings.Repeat("b", 185) + ".com" // 64 + 1 + 189 = 254
	tooLongEmail := maxLocal + "@" + strings.Repeat("b", 186) + ".com"

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr error
	}{
		{name: "simple lowercase", raw: "user@example.com", want: "user@example.com"},
		{name: "trim and lowercase", raw: "  User.Name+Tag@Sub.Example.COM \t", want: "user.name+tag@sub.example.com"},
		{name: "exact max length", raw: maxLocal + "@" + maxDomain, want: maxLocal + "@" + maxDomain},
		{name: "empty", raw: "", wantErr: domain.ErrValidation},
		{name: "spaces only", raw: "     ", wantErr: domain.ErrValidation},
		{name: "whitespace with newline", raw: "   \t\n ", wantErr: domain.ErrValidation},
		{name: "vertical tab disallowed", raw: "\vuser@example.com", wantErr: domain.ErrValidation},
		{name: "invalid utf8 disallowed", raw: "user\xff@example.com", wantErr: domain.ErrValidation},
		{name: "missing at sign", raw: "user.example.com", wantErr: domain.ErrValidation},
		{name: "multiple at signs", raw: "a@b@example.com", wantErr: domain.ErrValidation},
		{name: "missing local part", raw: "@example.com", wantErr: domain.ErrValidation},
		{name: "missing domain part", raw: "user@", wantErr: domain.ErrValidation},
		{name: "missing domain dot", raw: "user@localhost", wantErr: domain.ErrValidation},
		{name: "leading dot in domain", raw: "user@.example.com", wantErr: domain.ErrValidation},
		{name: "trailing dot in domain", raw: "user@example.com.", wantErr: domain.ErrValidation},
		{name: "consecutive dots in domain", raw: "user@example..com", wantErr: domain.ErrValidation},
		{name: "internal whitespace", raw: "user name@example.com", wantErr: domain.ErrValidation},
		{name: "control character", raw: "user@example.com\n", wantErr: domain.ErrValidation},
		{name: "exceeds max length", raw: tooLongEmail, wantErr: domain.ErrValidation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.ParseEmail(tc.raw)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseEmail(%q) error = %v, want errors.Is(_, %v)", tc.raw, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseEmail(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseEmail(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseUserName(t *testing.T) {
	exact20Korean := strings.Repeat("가", domain.MaxUserNameRunes)
	tooLong21Korean := strings.Repeat("가", domain.MaxUserNameRunes+1)

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr error
	}{
		{name: "simple korean", raw: "홍길동", want: "홍길동"},
		{name: "trim outer spaces", raw: "  Jane Doe  ", want: "Jane Doe"},
		{name: "exact 20 korean runes", raw: exact20Korean, want: exact20Korean},
		{name: "empty", raw: "", wantErr: domain.ErrValidation},
		{name: "whitespace only", raw: "   \t ", wantErr: domain.ErrValidation},
		{name: "exceeds 20 runes", raw: tooLong21Korean, wantErr: domain.ErrValidation},
		{name: "newline disallowed", raw: "홍길동\n관리자", wantErr: domain.ErrValidation},
		{name: "null byte disallowed", raw: "user\x00name", wantErr: domain.ErrValidation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.ParseUserName(tc.raw)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseUserName(%q) error = %v, want errors.Is(_, %v)", tc.raw, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseUserName(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseUserName(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestValidatePassword(t *testing.T) {
	exactMax := "a1" + strings.Repeat("x", domain.MaxPasswordRunes-2)
	tooLong := "a1" + strings.Repeat("x", domain.MaxPasswordRunes-1)

	tests := []struct {
		name    string
		raw     string
		wantErr error
	}{
		{name: "min valid length", raw: "abcd1234"},
		{name: "mixed case and symbols", raw: "P@ssw0rd!"},
		{name: "exact max length", raw: exactMax},
		{name: "empty", raw: "", wantErr: domain.ErrValidation},
		{name: "too short 7 chars", raw: "abc1234", wantErr: domain.ErrValidation},
		{name: "letters only", raw: "abcdefgh", wantErr: domain.ErrValidation},
		{name: "digits only", raw: "12345678", wantErr: domain.ErrValidation},
		{name: "symbols only", raw: "!@#$%^&*", wantErr: domain.ErrValidation},
		{name: "control char disallowed", raw: "abcd1234\n", wantErr: domain.ErrValidation},
		{name: "exceeds max length", raw: tooLong, wantErr: domain.ErrValidation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := domain.ValidatePassword(tc.raw)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ValidatePassword() error = %v, want errors.Is(_, %v)", err, tc.wantErr)
				}
				if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
					t.Fatalf("ValidatePassword() error leaked raw password: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidatePassword() unexpected error: %v", err)
			}
		})
	}
}

func TestParseRole(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    domain.Role
		wantErr error
	}{
		{name: "member", raw: "member", want: domain.RoleMember},
		{name: "admin", raw: "admin", want: domain.RoleAdmin},
		{name: "empty", raw: "", wantErr: domain.ErrValidation},
		{name: "uppercase rejected", raw: "ADMIN", wantErr: domain.ErrValidation},
		{name: "unknown role", raw: "superadmin", wantErr: domain.ErrValidation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.ParseRole(tc.raw)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseRole(%q) error = %v, want errors.Is(_, %v)", tc.raw, err, tc.wantErr)
				}
				if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
					t.Fatalf("ParseRole(%q) error leaked raw input: %v", tc.raw, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRole(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseRole(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestNewUser(t *testing.T) {
	t.Run("valid member normalizes fields", func(t *testing.T) {
		u, err := domain.NewUser("  Alice@Example.COM ", "  Alice  ", "hashed-pw", domain.RoleMember)
		if err != nil {
			t.Fatalf("NewUser() unexpected error: %v", err)
		}
		if u.Email != "alice@example.com" {
			t.Errorf("Email = %q, want %q", u.Email, "alice@example.com")
		}
		if u.Name != "Alice" {
			t.Errorf("Name = %q, want %q", u.Name, "Alice")
		}
		if u.Role != domain.RoleMember {
			t.Errorf("Role = %q, want %q", u.Role, domain.RoleMember)
		}
		if u.Provider != domain.AuthProviderEmail {
			t.Errorf("Provider = %q, want %q", u.Provider, domain.AuthProviderEmail)
		}
		if u.PasswordHash != "hashed-pw" {
			t.Errorf("PasswordHash = %q, want %q", u.PasswordHash, "hashed-pw")
		}
	})

	t.Run("rejects empty password hash", func(t *testing.T) {
		_, err := domain.NewUser("alice@example.com", "Alice", "   ", domain.RoleMember)
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("NewUser() error = %v, want ErrValidation", err)
		}
	})

	t.Run("rejects invalid role", func(t *testing.T) {
		_, err := domain.NewUser("alice@example.com", "Alice", "hashed-pw", domain.Role("root"))
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("NewUser() error = %v, want ErrValidation", err)
		}
	})

	t.Run("rejects invalid email and name", func(t *testing.T) {
		if _, err := domain.NewUser("bad-email", "Alice", "hashed-pw", domain.RoleMember); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("NewUser(bad email) error = %v, want ErrValidation", err)
		}
		if _, err := domain.NewUser("alice@example.com", "   ", "hashed-pw", domain.RoleMember); !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("NewUser(empty name) error = %v, want ErrValidation", err)
		}
	})
}

func TestUserSlogRedactsPasswordHash(t *testing.T) {
	u := domain.User{
		ID:           3,
		Email:        "member@example.com",
		Name:         "Member",
		Role:         domain.RoleMember,
		Provider:     domain.AuthProviderEmail,
		PasswordHash: "pbkdf2-sha256$200000$secret-salt$secret-key",
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("user loaded", slog.Any("user", u))
	if strings.Contains(buf.String(), "secret-salt") || strings.Contains(buf.String(), "secret-key") {
		t.Fatalf("slog output leaked PasswordHash: %s", buf.String())
	}
}

func TestUserJSONOmitsPasswordHash(t *testing.T) {
	now := time.Date(2026, 12, 17, 2, 0, 0, 0, time.UTC)
	u := domain.User{
		ID:           7,
		Email:        "admin@example.com",
		Name:         "관리자",
		Role:         domain.RoleAdmin,
		Provider:     domain.AuthProviderEmail,
		PasswordHash: "super-secret-hash-value",
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	raw, err := json.Marshal(u)
	if err != nil {
		t.Fatalf("json.Marshal(User) failed: %v", err)
	}
	if strings.Contains(string(raw), "super-secret-hash-value") || strings.Contains(string(raw), "password") {
		t.Fatalf("marshaled user JSON leaked password field: %s", raw)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	for _, key := range []string{"id", "email", "name", "role", "provider", "createdAt", "updatedAt"} {
		if _, ok := decoded[key]; !ok {
			t.Errorf("expected JSON key %q in %s", key, raw)
		}
	}
}
