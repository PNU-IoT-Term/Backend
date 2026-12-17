package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

const (
	// DefaultPBKDF2Iterations balances brute-force resistance and ROSA 200m CPU latency.
	DefaultPBKDF2Iterations = 200_000
	MinPBKDF2Iterations     = 10_000
	MaxPBKDF2Iterations     = 2_000_000

	// MaxPasswordBytes bounds password inputs before PBKDF2 to prevent CPU/memory DoS.
	MaxPasswordBytes = domain.MaxPasswordRunes * utf8.UTFMax

	pbkdf2Scheme  = "pbkdf2-sha256"
	pbkdf2SaltLen = 16
	pbkdf2KeyLen  = 32
)

// PasswordHasher hashes and verifies user passwords using PBKDF2-HMAC-SHA256.
type PasswordHasher struct {
	iterations int
}

// NewPasswordHasher creates a PasswordHasher with the given PBKDF2 iteration count.
func NewPasswordHasher(iterations int) (*PasswordHasher, error) {
	if iterations < MinPBKDF2Iterations || iterations > MaxPBKDF2Iterations {
		return nil, fmt.Errorf("pbkdf2 iterations %d out of allowed range [%d, %d]", iterations, MinPBKDF2Iterations, MaxPBKDF2Iterations)
	}
	return &PasswordHasher{iterations: iterations}, nil
}

// Hash derives a salted PBKDF2-SHA256 hash encoded as pbkdf2-sha256$<iter>$<salt>$<key>.
func (h *PasswordHasher) Hash(password string) (string, error) {
	if password == "" || len(password) > MaxPasswordBytes {
		return "", fmt.Errorf("password length out of allowed range: %w", domain.ErrValidation)
	}

	salt := make([]byte, pbkdf2SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}

	dk, err := pbkdf2.Key(sha256.New, password, salt, h.iterations, pbkdf2KeyLen)
	if err != nil {
		return "", fmt.Errorf("derive password key: %w", err)
	}

	return fmt.Sprintf(
		"%s$%d$%s$%s",
		pbkdf2Scheme,
		h.iterations,
		base64.RawURLEncoding.EncodeToString(salt),
		base64.RawURLEncoding.EncodeToString(dk),
	), nil
}

// Verify checks whether password matches the encoded hash string in constant time.
func (h *PasswordHasher) Verify(encodedHash, password string) bool {
	if password == "" || len(password) > MaxPasswordBytes {
		return false
	}

	parts := strings.Split(encodedHash, "$")
	if len(parts) != 4 || parts[0] != pbkdf2Scheme {
		return false
	}

	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < MinPBKDF2Iterations || iter > MaxPBKDF2Iterations {
		return false
	}

	salt, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(salt) != pbkdf2SaltLen {
		return false
	}

	want, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil || len(want) != pbkdf2KeyLen {
		return false
	}

	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}
