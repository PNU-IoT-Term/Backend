package config_test

import (
	"bytes"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"github.com/PNU-IoT-Term/Backend/internal/config"
)

const testJWTSecret = "0123456789abcdef0123456789abcdef"

func mapLookup(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		val, ok := env[key]
		return val, ok
	}
}

func baseEnv(overrides map[string]string) map[string]string {
	env := map[string]string{
		"JWT_SECRET": testJWTSecret,
	}
	maps.Copy(env, overrides)
	return env
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := config.Load(mapLookup(baseEnv(nil)))
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.Port != config.DefaultPort {
		t.Errorf("Port = %d, want %d", cfg.Port, config.DefaultPort)
	}
	if cfg.DBPath != config.DefaultDBPath {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, config.DefaultDBPath)
	}
	if cfg.JWTSecret != testJWTSecret {
		t.Errorf("JWTSecret mismatch")
	}
}

func TestLoadPort(t *testing.T) {
	tests := []struct {
		name          string
		val           string
		want          int
		wantErrSubstr string
	}{
		{name: "valid custom port", val: "9090", want: 9090},
		{name: "min port", val: "1", want: 1},
		{name: "max port", val: "65535", want: 65535},
		{name: "empty value fails", val: "", wantErrSubstr: "between 1 and 65535"},
		{name: "plus sign fails", val: "+8080", wantErrSubstr: "between 1 and 65535"},
		{name: "whitespace around number fails", val: " 8080 ", wantErrSubstr: "must be an integer"},
		{name: "non-numeric fails", val: "abc", wantErrSubstr: "must be an integer"},
		{name: "zero fails", val: "0", wantErrSubstr: "between 1 and 65535"},
		{name: "negative fails", val: "-1", wantErrSubstr: "between 1 and 65535"},
		{name: "above 65535 fails", val: "65536", wantErrSubstr: "between 1 and 65535"},
		{name: "huge overflow fails with range error", val: "99999999999999999999999", wantErrSubstr: "between 1 and 65535"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(mapLookup(baseEnv(map[string]string{"PORT": tc.val})))
			if tc.wantErrSubstr != "" {
				if err == nil {
					t.Fatalf("Load(PORT=%q) expected error containing %q, got %+v", tc.val, tc.wantErrSubstr, cfg)
				}
				if !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("Load(PORT=%q) error = %q, want substring %q", tc.val, err.Error(), tc.wantErrSubstr)
				}
				if cfg != (config.Config{}) {
					t.Fatalf("Load(PORT=%q) on error returned non-zero Config %+v", tc.val, cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load(PORT=%q) unexpected error: %v", tc.val, err)
			}
			if cfg.Port != tc.want {
				t.Errorf("Port = %d, want %d", cfg.Port, tc.want)
			}
		})
	}
}

func TestLoadDBPath(t *testing.T) {
	tests := []struct {
		name          string
		val           string
		want          string
		wantErrSubstr string
	}{
		{name: "absolute file path", val: "/tmp/data/custom.db", want: "/tmp/data/custom.db"},
		{name: "hidden file path is valid", val: "/tmp/data/.hidden.db", want: "/tmp/data/.hidden.db"},
		{name: "relative file path cleaned", val: "./data/../local.db", want: "local.db"},
		{name: "in-memory sqlite path", val: ":memory:", want: ":memory:"},
		{name: "empty value fails", val: "", wantErrSubstr: "must not be empty"},
		{name: "whitespace only fails", val: "   ", wantErrSubstr: "must not be empty"},
		{name: "leading or trailing whitespace fails", val: " /tmp/data/app.db ", wantErrSubstr: "whitespace"},
		{name: "file URI fails", val: "file:///tmp/a.db?mode=ro", wantErrSubstr: "not a URI"},
		{name: "trailing slash directory fails", val: "/tmp/data/", wantErrSubstr: "not a directory"},
		{name: "trailing dot directory fails", val: "/tmp/data/.", wantErrSubstr: "not a directory"},
		{name: "trailing dotdot directory fails", val: "/tmp/data/..", wantErrSubstr: "not a directory"},
		{name: "nested parent traversal directory fails", val: "../..", wantErrSubstr: "not a directory"},
		{name: "relative parent traversal directory fails", val: "a/../../..", wantErrSubstr: "not a directory"},
		{name: "root directory fails", val: "/", wantErrSubstr: "not a directory"},
		{name: "dot directory fails", val: ".", wantErrSubstr: "not a directory"},
		{name: "parent directory fails", val: "..", wantErrSubstr: "not a directory"},
		{name: "path with NUL byte fails", val: "/tmp/bad\x00.db", wantErrSubstr: "control characters"},
		{name: "path with newline fails", val: "/tmp/bad\n.db", wantErrSubstr: "control characters"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(mapLookup(baseEnv(map[string]string{"DB_PATH": tc.val})))
			if tc.wantErrSubstr != "" {
				if err == nil {
					t.Fatalf("Load(DB_PATH=%q) expected error containing %q, got %+v", tc.val, tc.wantErrSubstr, cfg)
				}
				if !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("Load(DB_PATH=%q) error = %q, want substring %q", tc.val, err.Error(), tc.wantErrSubstr)
				}
				if cfg != (config.Config{}) {
					t.Fatalf("Load(DB_PATH=%q) on error returned non-zero Config %+v", tc.val, cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load(DB_PATH=%q) unexpected error: %v", tc.val, err)
			}
			if cfg.DBPath != tc.want {
				t.Errorf("DBPath = %q, want %q", cfg.DBPath, tc.want)
			}
		})
	}
}

func TestLoadNilLookupUsesOSEnv(t *testing.T) {
	t.Setenv("PORT", "8081")
	t.Setenv("DB_PATH", "/tmp/data/env.db")
	t.Setenv("JWT_SECRET", testJWTSecret)

	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatalf("Load(nil) unexpected error: %v", err)
	}
	if cfg.Port != 8081 {
		t.Errorf("Port = %d, want 8081", cfg.Port)
	}
	if cfg.DBPath != "/tmp/data/env.db" {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, "/tmp/data/env.db")
	}
	if cfg.JWTSecret != testJWTSecret {
		t.Errorf("JWTSecret mismatch")
	}
}

func TestLoadGitHub(t *testing.T) {
	const (
		id     = "GITHUB_CLIENT_ID"
		secret = "GITHUB_CLIENT_SECRET"
	)
	tests := []struct {
		name          string
		env           map[string]string
		wantErrSubstr string
	}{
		{name: "both unset disables github", env: nil},
		{name: "both empty disables github", env: map[string]string{id: "", secret: ""}},
		{name: "both set", env: map[string]string{id: "id", secret: "secret"}},
		{name: "only id fails", env: map[string]string{id: "id"}, wantErrSubstr: "must be set together"},
		{name: "only secret fails", env: map[string]string{secret: "secret"}, wantErrSubstr: "must be set together"},
		{name: "id whitespace only fails", env: map[string]string{id: "   ", secret: "secret"}, wantErrSubstr: "invalid GITHUB_CLIENT_ID: must not be blank"},
		{name: "secret whitespace only fails", env: map[string]string{id: "id", secret: " \t"}, wantErrSubstr: "invalid GITHUB_CLIENT_SECRET: must not be blank"},
		{name: "id leading space fails", env: map[string]string{id: " id", secret: "secret"}, wantErrSubstr: "invalid GITHUB_CLIENT_ID: must not contain whitespace"},
		{name: "id trailing newline fails", env: map[string]string{id: "id\n", secret: "secret"}, wantErrSubstr: "invalid GITHUB_CLIENT_ID: must not contain whitespace"},
		{name: "secret trailing space fails", env: map[string]string{id: "id", secret: "secret "}, wantErrSubstr: "invalid GITHUB_CLIENT_SECRET: must not contain whitespace"},
		{name: "secret trailing CRLF fails", env: map[string]string{id: "id", secret: "secret\r\n"}, wantErrSubstr: "invalid GITHUB_CLIENT_SECRET: must not contain whitespace"},
		{name: "secret control char fails", env: map[string]string{id: "id", secret: "sec\x00ret"}, wantErrSubstr: "invalid GITHUB_CLIENT_SECRET: must not contain whitespace or control characters"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(mapLookup(baseEnv(tc.env)))
			if tc.wantErrSubstr != "" {
				if err == nil {
					t.Fatalf("Load() expected error containing %q, got %+v", tc.wantErrSubstr, cfg)
				}
				if !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("Load() error = %q, want substring %q", err.Error(), tc.wantErrSubstr)
				}
				if v := tc.env[secret]; v != "" && strings.Contains(err.Error(), v) {
					t.Fatalf("Load() error %q leaks the client secret", err.Error())
				}
				if cfg != (config.Config{}) {
					t.Fatalf("Load() on error returned non-zero Config %+v", cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}
			if cfg.GitHubClientID != tc.env[id] || cfg.GitHubClientSecret != tc.env[secret] {
				t.Errorf("GitHub credentials = (%q, %q), want (%q, %q)",
					cfg.GitHubClientID, cfg.GitHubClientSecret, tc.env[id], tc.env[secret])
			}
		})
	}
}

func TestLoadJWTSecretStrictFailFast(t *testing.T) {
	tests := []struct {
		name          string
		env           map[string]string
		wantErrSubstr string
	}{
		{name: "unset fails fast", env: nil, wantErrSubstr: "JWT_SECRET"},
		{name: "empty fails fast", env: map[string]string{"JWT_SECRET": ""}, wantErrSubstr: "JWT_SECRET"},
		{name: "blank fails fast", env: map[string]string{"JWT_SECRET": "   "}, wantErrSubstr: "JWT_SECRET"},
		{name: "short 31-byte secret fails fast", env: map[string]string{"JWT_SECRET": strings.Repeat("a", 31)}, wantErrSubstr: "32"},
		{name: "trailing newline fails fast", env: map[string]string{"JWT_SECRET": testJWTSecret + "\n"}, wantErrSubstr: "whitespace"},
		{name: "embedded space fails fast", env: map[string]string{"JWT_SECRET": "0123456789abcdef 123456789abcdef"}, wantErrSubstr: "whitespace"},
		{name: "control char fails fast", env: map[string]string{"JWT_SECRET": "0123456789abcdef\x00123456789abcdef"}, wantErrSubstr: "control characters"},
		{name: "valid 32-byte secret passes", env: map[string]string{"JWT_SECRET": testJWTSecret}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(mapLookup(tc.env))
			if tc.wantErrSubstr != "" {
				if err == nil {
					t.Fatalf("Load() expected error containing %q, got %+v", tc.wantErrSubstr, cfg)
				}
				if !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("Load() error = %q, want substring %q", err.Error(), tc.wantErrSubstr)
				}
				if s := tc.env["JWT_SECRET"]; len(s) >= 8 && strings.Contains(err.Error(), s) {
					t.Fatalf("Load() error leaked JWT_SECRET: %q", err.Error())
				}
				if cfg != (config.Config{}) {
					t.Fatalf("Load() on error returned non-zero Config %+v", cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}
			if cfg.JWTSecret != testJWTSecret {
				t.Errorf("JWTSecret mismatch")
			}
		})
	}
}

func TestLoadAdminBootstrap(t *testing.T) {
	const (
		emailKey = "ADMIN_EMAIL"
		passKey  = "ADMIN_PASSWORD"
	)
	tests := []struct {
		name          string
		env           map[string]string
		wantEmail     string
		wantPass      string
		wantErrSubstr string
	}{
		{name: "both unset disables seed", env: nil},
		{name: "both empty disables seed", env: map[string]string{emailKey: "", passKey: ""}},
		{name: "both valid normalizes email", env: map[string]string{emailKey: " Admin@Example.COM ", passKey: "AdminPass1!"}, wantEmail: "admin@example.com", wantPass: "AdminPass1!"},
		{name: "only email fails", env: map[string]string{emailKey: "admin@example.com"}, wantErrSubstr: "must be set together"},
		{name: "only password fails", env: map[string]string{passKey: "AdminPass1!"}, wantErrSubstr: "must be set together"},
		{name: "invalid email fails", env: map[string]string{emailKey: "not-an-email", passKey: "AdminPass1!"}, wantErrSubstr: "ADMIN_EMAIL"},
		{name: "blank email fails", env: map[string]string{emailKey: "   ", passKey: "AdminPass1!"}, wantErrSubstr: "ADMIN_EMAIL"},
		{name: "weak password fails without leaking", env: map[string]string{emailKey: "admin@example.com", passKey: "weakonly"}, wantErrSubstr: "ADMIN_PASSWORD"},
		{name: "password with trailing newline fails without leaking", env: map[string]string{emailKey: "admin@example.com", passKey: "AdminPass1!\n"}, wantErrSubstr: "ADMIN_PASSWORD"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(mapLookup(baseEnv(tc.env)))
			if tc.wantErrSubstr != "" {
				if err == nil {
					t.Fatalf("Load() expected error containing %q, got %+v", tc.wantErrSubstr, cfg)
				}
				if !strings.Contains(err.Error(), tc.wantErrSubstr) {
					t.Fatalf("Load() error = %q, want substring %q", err.Error(), tc.wantErrSubstr)
				}
				if p := tc.env[passKey]; p != "" && strings.Contains(err.Error(), p) {
					t.Fatalf("Load() error leaked ADMIN_PASSWORD: %q", err.Error())
				}
				if cfg != (config.Config{}) {
					t.Fatalf("Load() on error returned non-zero Config %+v", cfg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}
			if cfg.AdminEmail != tc.wantEmail || cfg.AdminPassword != tc.wantPass {
				t.Errorf("Admin = (%q, %q), want (%q, %q)", cfg.AdminEmail, cfg.AdminPassword, tc.wantEmail, tc.wantPass)
			}
		})
	}
}

func TestConfigLogValueRedactsSecrets(t *testing.T) {
	cfg := config.Config{
		Port:               8080,
		DBPath:             "/tmp/test.db",
		GitHubClientID:     "gh-id",
		GitHubClientSecret: "super-gh-secret",
		JWTSecret:          "super-jwt-secret-0123456789abcdef",
		AdminEmail:         "admin@example.com",
		AdminPassword:      "SuperAdminPass1!",
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("config loaded", slog.Any("cfg", cfg))
	out := buf.String()
	for _, secret := range []string{cfg.GitHubClientSecret, cfg.JWTSecret, cfg.AdminPassword} {
		if strings.Contains(out, secret) {
			t.Fatalf("Config.LogValue leaked secret %q: %s", secret, out)
		}
	}
}
