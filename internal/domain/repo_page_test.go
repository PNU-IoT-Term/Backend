package domain_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

func TestParseRepoSegment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "typical org name", raw: "PNU-IoT-Term", want: "PNU-IoT-Term"},
		{name: "dots and underscores", raw: "my_repo.v1", want: "my_repo.v1"},
		{name: "single char", raw: "a", want: "a"},
		{name: "max length 100", raw: strings.Repeat("a", domain.MaxRepoSegmentLength), want: strings.Repeat("a", domain.MaxRepoSegmentLength)},
		{name: "empty", raw: "", wantErr: true},
		{name: "whitespace only", raw: "   ", wantErr: true},
		{name: "leading whitespace", raw: " secret-seg", wantErr: true},
		{name: "trailing whitespace", raw: "secret-seg ", wantErr: true},
		{name: "single dot", raw: ".", wantErr: true},
		{name: "double dot", raw: "..", wantErr: true},
		{name: "contains slash", raw: "a/b", wantErr: true},
		{name: "contains space", raw: "my repo", wantErr: true},
		{name: "disallowed symbol", raw: "repo@1", wantErr: true},
		{name: "non-ascii", raw: "레포", wantErr: true},
		{name: "control char", raw: "repo\x00", wantErr: true},
		{name: "exceeds max length", raw: strings.Repeat("a", domain.MaxRepoSegmentLength+1), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := domain.ParseRepoSegment(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("ParseRepoSegment(%q) error = %v, want ErrValidation", tc.raw, err)
				}
				if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
					t.Fatalf("ParseRepoSegment(%q) echoed untrusted input in error: %q", tc.raw, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRepoSegment(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseRepoSegment(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseRepoID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		wantOwner string
		wantName  string
		wantID    string
		wantErr   bool
	}{
		{
			name:      "preserves case",
			raw:       "PNU-IoT-Term/Frontend",
			wantOwner: "PNU-IoT-Term",
			wantName:  "Frontend",
			wantID:    "PNU-IoT-Term/Frontend",
		},
		{
			name:      "dots and hyphens",
			raw:       "org.name/my-repo_1",
			wantOwner: "org.name",
			wantName:  "my-repo_1",
			wantID:    "org.name/my-repo_1",
		},
		{name: "empty", raw: "", wantErr: true},
		{name: "missing slash", raw: "PNU-IoT-Term", wantErr: true},
		{name: "missing owner", raw: "/Frontend", wantErr: true},
		{name: "missing name", raw: "PNU-IoT-Term/", wantErr: true},
		{name: "extra slash", raw: "a/b/c", wantErr: true},
		{name: "dotdot owner", raw: "../Frontend", wantErr: true},
		{name: "dotdot name", raw: "PNU-IoT-Term/..", wantErr: true},
		{name: "single dot owner", raw: "./Frontend", wantErr: true},
		{name: "single dot name", raw: "PNU-IoT-Term/.", wantErr: true},
		{name: "owner exceeds max length", raw: strings.Repeat("a", domain.MaxRepoSegmentLength+1) + "/Frontend", wantErr: true},
		{name: "name exceeds max length", raw: "PNU-IoT-Term/" + strings.Repeat("b", domain.MaxRepoSegmentLength+1), wantErr: true},
		{name: "surrounding whitespace", raw: " PNU-IoT-Term/Frontend ", wantErr: true},
		{name: "newline in name", raw: "PNU-IoT-Term/Frontend\n", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			owner, name, id, err := domain.ParseRepoID(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("ParseRepoID(%q) error = %v, want ErrValidation", tc.raw, err)
				}
				if owner != "" || name != "" || id != "" {
					t.Fatalf("ParseRepoID(%q) on error returned non-zero values (%q, %q, %q)", tc.raw, owner, name, id)
				}
				if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
					t.Fatalf("ParseRepoID(%q) echoed untrusted input in error: %q", tc.raw, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRepoID(%q) unexpected error: %v", tc.raw, err)
			}
			if owner != tc.wantOwner || name != tc.wantName || id != tc.wantID {
				t.Fatalf("ParseRepoID(%q) = (%q, %q, %q), want (%q, %q, %q)",
					tc.raw, owner, name, id, tc.wantOwner, tc.wantName, tc.wantID)
			}
		})
	}
}

func TestParseGitHubLogin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "standard login", raw: "octocat", want: "octocat"},
		{name: "mixed case and hyphen", raw: "PNU-User_1", want: "PNU-User_1"},
		{name: "max length 100", raw: strings.Repeat("u", domain.MaxRepoSegmentLength), want: strings.Repeat("u", domain.MaxRepoSegmentLength)},
		{name: "empty", raw: "", wantErr: true},
		{name: "whitespace", raw: " octocat ", wantErr: true},
		{name: "slash", raw: "org/user", wantErr: true},
		{name: "single dot", raw: ".", wantErr: true},
		{name: "double dot", raw: "..", wantErr: true},
		{name: "non-ascii", raw: "유저", wantErr: true},
		{name: "exceeds max length", raw: strings.Repeat("u", domain.MaxRepoSegmentLength+1), wantErr: true},
		{name: "control char", raw: "octo\ncat", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := domain.ParseGitHubLogin(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("ParseGitHubLogin(%q) error = %v, want ErrValidation", tc.raw, err)
				}
				if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
					t.Fatalf("ParseGitHubLogin(%q) echoed untrusted input in error: %q", tc.raw, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseGitHubLogin(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseGitHubLogin(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseRepoEmoji(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "single emoji", raw: "📦", want: "📦"},
		{name: "variation selector emoji", raw: "🖥️", want: "🖥️"},
		{name: "trims surrounding spaces", raw: "  ☁️  ", want: "☁️"},
		{name: "max 32 UTF-8 bytes ascii", raw: strings.Repeat("a", domain.MaxRepoEmojiBytes), want: strings.Repeat("a", domain.MaxRepoEmojiBytes)},
		{name: "max 32 UTF-8 bytes multibyte", raw: strings.Repeat("📦", 8), want: strings.Repeat("📦", 8)},
		{name: "empty", raw: "", wantErr: true},
		{name: "whitespace only", raw: "   ", wantErr: true},
		{name: "invalid UTF-8", raw: "\xff", wantErr: true},
		{name: "newline control char", raw: "📦\n", wantErr: true},
		{name: "unicode line separator", raw: "📦\u2028", wantErr: true},
		{name: "unicode paragraph separator", raw: "📦\u2029", wantErr: true},
		{name: "tab control char", raw: "\t📦", wantErr: true},
		{name: "nul control char", raw: "📦\x00", wantErr: true},
		{name: "exceeds 32 UTF-8 bytes by one", raw: strings.Repeat("a", domain.MaxRepoEmojiBytes+1), wantErr: true},
		{name: "exceeds 32 UTF-8 bytes multibyte", raw: strings.Repeat("📦", 9), wantErr: true}, // 9 * 4 = 36 bytes
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := domain.ParseRepoEmoji(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("ParseRepoEmoji(%q) error = %v, want ErrValidation", tc.raw, err)
				}
				if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
					t.Fatalf("ParseRepoEmoji(%q) echoed untrusted input in error: %q", tc.raw, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRepoEmoji(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseRepoEmoji(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseRepoDescription(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{name: "normal korean and ascii", raw: "DevLedger React 프론트엔드", want: "DevLedger React 프론트엔드"},
		{name: "trims surrounding spaces", raw: "  한 줄 설명  ", want: "한 줄 설명"},
		{name: "max 100 korean runes", raw: strings.Repeat("가", domain.MaxRepoDescriptionRunes), want: strings.Repeat("가", domain.MaxRepoDescriptionRunes)},
		{name: "empty", raw: "", wantErr: true},
		{name: "whitespace only", raw: "   ", wantErr: true},
		{name: "invalid UTF-8", raw: "desc\xff", wantErr: true},
		{name: "contains newline", raw: "line1\nline2", wantErr: true},
		{name: "trailing newline", raw: "desc\n", wantErr: true},
		{name: "leading tab", raw: "\tdesc", wantErr: true},
		{name: "unicode line separator", raw: "line1\u2028line2", wantErr: true},
		{name: "unicode paragraph separator", raw: "line1\u2029line2", wantErr: true},
		{name: "contains carriage return", raw: "line1\rline2", wantErr: true},
		{name: "contains tab", raw: "col1\tcol2", wantErr: true},
		{name: "contains nul", raw: "desc\x00", wantErr: true},
		{name: "exceeds 100 runes", raw: strings.Repeat("가", domain.MaxRepoDescriptionRunes+1), wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := domain.ParseRepoDescription(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("ParseRepoDescription(%q) error = %v, want ErrValidation", tc.raw, err)
				}
				if tc.raw != "" && strings.Contains(err.Error(), tc.raw) {
					t.Fatalf("ParseRepoDescription(%q) echoed untrusted input in error: %q", tc.raw, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseRepoDescription(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseRepoDescription(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestNormalizeEnvList(t *testing.T) {
	t.Parallel()

	maxItems := make([]string, domain.MaxRepoEnvItems)
	for i := range maxItems {
		maxItems[i] = "env-" + string(rune('a'+i))
	}
	tooManyItems := append(slices.Clone(maxItems), "env-extra")

	tests := []struct {
		name    string
		raw     []string
		want    []string
		wantErr bool
	}{
		{name: "nil becomes empty non-nil slice", raw: nil, want: []string{}},
		{name: "empty slice", raw: []string{}, want: []string{}},
		{
			name: "trims and deduplicates case-insensitively keeping first spelling",
			raw:  []string{" React 18 ", "Vite", "react 18", "GO 1.24", "vite"},
			want: []string{"React 18", "Vite", "GO 1.24"},
		},
		{name: "exact max items", raw: maxItems, want: maxItems},
		{name: "exact max item runes", raw: []string{strings.Repeat("한", domain.MaxRepoEnvItemRunes)}, want: []string{strings.Repeat("한", domain.MaxRepoEnvItemRunes)}},
		{name: "empty item", raw: []string{""}, wantErr: true},
		{name: "whitespace-only item", raw: []string{"   "}, wantErr: true},
		{name: "exceeds max item count", raw: tooManyItems, wantErr: true},
		{name: "exceeds max item count even with duplicates", raw: slices.Repeat([]string{"React"}, domain.MaxRepoEnvItems+1), wantErr: true},
		{name: "exceeds max item runes", raw: []string{strings.Repeat("한", domain.MaxRepoEnvItemRunes+1)}, wantErr: true},
		{name: "contains newline", raw: []string{"React\n18"}, wantErr: true},
		{name: "leading tab", raw: []string{"\tReact"}, wantErr: true},
		{name: "duplicate with control char", raw: []string{"React", "React\n"}, wantErr: true},
		{name: "unicode line separator", raw: []string{"React\u202818"}, wantErr: true},
		{name: "contains tab", raw: []string{"React\t18"}, wantErr: true},
		{name: "invalid UTF-8", raw: []string{"React\xff"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := domain.NormalizeEnvList(tc.raw)
			if tc.wantErr {
				if !errors.Is(err, domain.ErrValidation) {
					t.Fatalf("NormalizeEnvList(%v) error = %v, want ErrValidation", tc.raw, err)
				}
				for _, item := range tc.raw {
					if item != "" && strings.Contains(err.Error(), item) {
						t.Fatalf("NormalizeEnvList(%v) echoed untrusted input %q in error: %q", tc.raw, item, err.Error())
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("NormalizeEnvList(%v) unexpected error: %v", tc.raw, err)
			}
			if got == nil {
				t.Fatal("NormalizeEnvList returned nil slice, want non-nil empty slice")
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("NormalizeEnvList(%v) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}

	t.Run("defensive copy blocks external mutation", func(t *testing.T) {
		t.Parallel()

		input := []string{"React 18", "Vite"}
		got, err := domain.NormalizeEnvList(input)
		if err != nil {
			t.Fatalf("NormalizeEnvList unexpected error: %v", err)
		}
		input[0] = "MUTATED"
		if got[0] != "React 18" {
			t.Fatalf("NormalizeEnvList shares backing array with input: got[0] = %q", got[0])
		}
	})
}

func TestNewRepoPage(t *testing.T) {
	t.Parallel()

	t.Run("valid construction", func(t *testing.T) {
		t.Parallel()

		envIn := []string{" React 18 ", "Vite", "react 18"}
		page, err := domain.NewRepoPage("PNU-IoT-Term/Frontend", " 🖥️ ", "  DevLedger 프론트엔드  ", envIn)
		if err != nil {
			t.Fatalf("NewRepoPage unexpected error: %v", err)
		}
		if page.ID != "PNU-IoT-Term/Frontend" || page.Owner != "PNU-IoT-Term" || page.Name != "Frontend" {
			t.Fatalf("unexpected identity fields: %+v", page)
		}
		if page.Emoji != "🖥️" || page.Description != "DevLedger 프론트엔드" {
			t.Fatalf("unexpected metadata fields: %+v", page)
		}
		if !slices.Equal(page.Env, []string{"React 18", "Vite"}) {
			t.Fatalf("page.Env = %v, want [React 18 Vite]", page.Env)
		}
		envIn[0] = "MUTATED"
		if page.Env[0] != "React 18" {
			t.Fatalf("page.Env mutated via caller slice: %v", page.Env)
		}
	})

	t.Run("nil env initializes empty slice", func(t *testing.T) {
		t.Parallel()

		page, err := domain.NewRepoPage("PNU-IoT-Term/Backend", "📦", "Go 백엔드", nil)
		if err != nil {
			t.Fatalf("NewRepoPage unexpected error: %v", err)
		}
		if page.Env == nil || len(page.Env) != 0 {
			t.Fatalf("page.Env = %#v, want non-nil empty slice", page.Env)
		}
	})

	invalidCases := []struct {
		name        string
		id          string
		emoji       string
		description string
		env         []string
	}{
		{name: "invalid id", id: "bad-id", emoji: "📦", description: "desc"},
		{name: "invalid emoji", id: "org/repo", emoji: "", description: "desc"},
		{name: "invalid description", id: "org/repo", emoji: "📦", description: "   "},
		{name: "invalid env", id: "org/repo", emoji: "📦", description: "desc", env: []string{""}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := domain.NewRepoPage(tc.id, tc.emoji, tc.description, tc.env)
			if !errors.Is(err, domain.ErrValidation) {
				t.Fatalf("NewRepoPage error = %v, want ErrValidation", err)
			}
		})
	}
}

func TestRepoPageJSONSerialization(t *testing.T) {
	t.Parallel()

	page, err := domain.NewRepoPage("PNU-IoT-Term/Frontend", "🖥️", "프론트엔드", nil)
	if err != nil {
		t.Fatalf("NewRepoPage unexpected error: %v", err)
	}
	page.CreatedAt = time.Date(2026, 12, 17, 9, 15, 0, 0, time.UTC)

	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("json.Marshal(page) failed: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}

	wantKeys := []string{"id", "owner", "name", "emoji", "description", "env", "createdAt"}
	if len(decoded) != len(wantKeys) {
		t.Fatalf("JSON key count = %d (%v), want %d (%v)", len(decoded), decoded, len(wantKeys), wantKeys)
	}
	for _, k := range wantKeys {
		if _, ok := decoded[k]; !ok {
			t.Errorf("missing JSON key %q in %s", k, string(raw))
		}
	}
	envVal, ok := decoded["env"].([]any)
	if !ok || len(envVal) != 0 {
		t.Fatalf("JSON env = %#v, want empty array []", decoded["env"])
	}
}
