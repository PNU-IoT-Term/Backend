package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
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

	return Config{
		Port:               port,
		DBPath:             dbPath,
		GitHubClientID:     clientID,
		GitHubClientSecret: clientSecret,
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
