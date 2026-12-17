package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/PNU-IoT-Term/Backend/internal/auth"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

const (
	// DefaultPort is the default non-privileged HTTP port compatible with OpenShift restricted-v2 SCC.
	DefaultPort = 8080
	// DefaultDBPath is the default SQLite file path under a writable volume for readOnlyRootFilesystem containers.
	DefaultDBPath = "/tmp/data/postmortem.db"

	minPort = 1
	maxPort = 65535
)

// Config holds validated 12-Factor runtime configuration for the backend server.
type Config struct {
	Port   int
	DBPath string
	// GitHub OAuth App credentials. Both empty disables GitHub account linking.
	GitHubClientID     string
	GitHubClientSecret string
	// JWTSecret signs and verifies HS256 auth cookies (required, >= 32 bytes).
	JWTSecret string
	// Optional initial admin bootstrap credentials. Both empty disables seeding.
	AdminEmail    string
	AdminPassword string
}

// LogValue redacts secret fields so Config can never accidentally leak credentials to slog.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int("port", c.Port),
		slog.String("db_path", c.DBPath),
		slog.Bool("github_oauth_enabled", c.GitHubClientID != ""),
		slog.Bool("jwt_secret_set", c.JWTSecret != ""),
		slog.Bool("admin_bootstrap_enabled", c.AdminEmail != ""),
	)
}

// Load reads and validates runtime configuration using lookupEnv.
// If lookupEnv is nil, os.LookupEnv is used.
func Load(lookupEnv func(string) (string, bool)) (Config, error) {
	if lookupEnv == nil {
		lookupEnv = os.LookupEnv
	}

	port, err := parsePort(lookupEnv)
	if err != nil {
		return Config{}, err
	}

	dbPath, err := parseDBPath(lookupEnv)
	if err != nil {
		return Config{}, err
	}

	clientID, err := parseGitHubVar(lookupEnv, "GITHUB_CLIENT_ID")
	if err != nil {
		return Config{}, err
	}
	clientSecret, err := parseGitHubVar(lookupEnv, "GITHUB_CLIENT_SECRET")
	if err != nil {
		return Config{}, err
	}
	if (clientID == "") != (clientSecret == "") {
		return Config{}, errors.New("GITHUB_CLIENT_ID and GITHUB_CLIENT_SECRET must be set together")
	}

	jwtSecret, err := parseJWTSecret(lookupEnv)
	if err != nil {
		return Config{}, err
	}

	adminEmail, adminPassword, err := parseAdminBootstrap(lookupEnv)
	if err != nil {
		return Config{}, err
	}

	return Config{
		Port:               port,
		DBPath:             dbPath,
		GitHubClientID:     clientID,
		GitHubClientSecret: clientSecret,
		JWTSecret:          jwtSecret,
		AdminEmail:         adminEmail,
		AdminPassword:      adminPassword,
	}, nil
}

func parsePort(lookupEnv func(string) (string, bool)) (int, error) {
	raw, ok := lookupEnv("PORT")
	if !ok {
		return DefaultPort, nil
	}

	// Reject explicit signs or whitespace; require a plain base-10 unsigned port number.
	if raw == "" || raw[0] == '+' || raw[0] == '-' {
		return 0, fmt.Errorf("invalid PORT %q: must be an integer between %d and %d", raw, minPort, maxPort)
	}

	parsed, err := strconv.ParseUint(raw, 10, 16)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return 0, fmt.Errorf("invalid PORT %q: must be between %d and %d", raw, minPort, maxPort)
		}
		return 0, fmt.Errorf("invalid PORT %q: must be an integer", raw)
	}
	port := int(parsed)
	if port < minPort || port > maxPort {
		return 0, fmt.Errorf("invalid PORT %d: must be between %d and %d", port, minPort, maxPort)
	}
	return port, nil
}

func parseDBPath(lookupEnv func(string) (string, bool)) (string, error) {
	raw, ok := lookupEnv("DB_PATH")
	if !ok {
		return DefaultDBPath, nil
	}

	if strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("invalid DB_PATH: must not contain control characters")
	}

	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("invalid DB_PATH: must not be empty")
	}
	if trimmed != raw {
		return "", fmt.Errorf("invalid DB_PATH %q: must not have leading or trailing whitespace", raw)
	}
	if trimmed == ":memory:" {
		return trimmed, nil
	}
	if strings.HasPrefix(trimmed, "file:") {
		return "", fmt.Errorf("invalid DB_PATH %q: must be a filesystem path, not a URI", raw)
	}
	if hasDirectorySuffix(trimmed) {
		return "", fmt.Errorf("invalid DB_PATH %q: must point to a file, not a directory", raw)
	}

	cleaned := filepath.Clean(trimmed)
	base := filepath.Base(cleaned)
	if base == "." || base == ".." || base == string(filepath.Separator) {
		return "", fmt.Errorf("invalid DB_PATH %q: must point to a file, not a directory", raw)
	}
	return cleaned, nil
}

// parseGitHubVar returns an OAuth credential, rejecting any whitespace or control character.
// The value is never echoed in errors because it may be a secret.
func parseGitHubVar(lookupEnv func(string) (string, bool), key string) (string, error) {
	raw, _ := lookupEnv(key)
	if raw == "" {
		return "", nil
	}
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("invalid %s: must not be blank", key)
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", fmt.Errorf("invalid %s: must not contain whitespace or control characters", key)
	}
	return raw, nil
}

// parseJWTSecret requires a non-empty HS256 secret of at least 32 bytes without whitespace or control chars.
// The secret value is never echoed in errors.
func parseJWTSecret(lookupEnv func(string) (string, bool)) (string, error) {
	raw, ok := lookupEnv("JWT_SECRET")
	if !ok || raw == "" {
		return "", errors.New("JWT_SECRET is required")
	}
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("invalid JWT_SECRET: must not be blank")
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", errors.New("invalid JWT_SECRET: must not contain whitespace or control characters")
	}
	if len(raw) < auth.MinJWTSecretBytes {
		return "", fmt.Errorf("invalid JWT_SECRET: must be at least %d bytes", auth.MinJWTSecretBytes)
	}
	return raw, nil
}

// parseAdminBootstrap validates optional initial admin seed credentials.
// The password value is never echoed in errors.
func parseAdminBootstrap(lookupEnv func(string) (string, bool)) (string, string, error) {
	rawEmail, _ := lookupEnv("ADMIN_EMAIL")
	rawPassword, _ := lookupEnv("ADMIN_PASSWORD")
	if rawEmail == "" && rawPassword == "" {
		return "", "", nil
	}
	if rawEmail == "" || rawPassword == "" {
		return "", "", errors.New("ADMIN_EMAIL and ADMIN_PASSWORD must be set together")
	}

	email, err := domain.ParseEmail(rawEmail)
	if err != nil {
		return "", "", fmt.Errorf("invalid ADMIN_EMAIL: %w", err)
	}
	if err := domain.ValidatePassword(rawPassword); err != nil {
		return "", "", fmt.Errorf("invalid ADMIN_PASSWORD: %w", err)
	}
	return email, rawPassword, nil
}

func hasDirectorySuffix(p string) bool {
	sep := string(filepath.Separator)
	suffixes := []string{"/", "/.", "/.."}
	if sep != "/" {
		suffixes = append(suffixes, sep, sep+".", sep+"..")
	}
	for _, s := range suffixes {
		if strings.HasSuffix(p, s) {
			return true
		}
	}
	return false
}
