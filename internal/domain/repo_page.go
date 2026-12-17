package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MaxRepoSegmentLength    = 100
	MaxRepoEmojiBytes       = 32
	MaxRepoDescriptionRunes = 100
	MaxRepoEnvItems         = 20
	MaxRepoEnvItemRunes     = 50
)

// RepoPage represents shared team metadata attached to a GitHub repository.
type RepoPage struct {
	ID          string    `json:"id"`
	Owner       string    `json:"owner"`
	Name        string    `json:"name"`
	Emoji       string    `json:"emoji"`
	Description string    `json:"description"`
	Env         []string  `json:"env"`
	CreatedAt   time.Time `json:"createdAt"`
}

func isRepoSegmentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '.' || b == '_' || b == '-'
}

func isDisallowedSingleLineRune(r rune) bool {
	return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
}

func parseSingleLineText(raw, field string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("%s must be valid UTF-8: %w", field, ErrValidation)
	}
	if strings.ContainsFunc(raw, isDisallowedSingleLineRune) {
		return "", fmt.Errorf("%s must not contain control characters: %w", field, ErrValidation)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%s must not be empty: %w", field, ErrValidation)
	}
	return trimmed, nil
}

// ParseRepoSegment validates a single GitHub repository owner or name segment.
func ParseRepoSegment(raw string) (string, error) {
	if raw == "" || len(raw) > MaxRepoSegmentLength || raw == "." || raw == ".." {
		return "", fmt.Errorf("invalid repository segment: %w", ErrValidation)
	}
	for i := 0; i < len(raw); i++ {
		if !isRepoSegmentByte(raw[i]) {
			return "", fmt.Errorf("invalid repository segment: %w", ErrValidation)
		}
	}
	return raw, nil
}

// ParseRepoID validates an "owner/name" repository identifier while preserving original casing.
func ParseRepoID(raw string) (owner, name, id string, err error) {
	ownerRaw, nameRaw, ok := strings.Cut(raw, "/")
	if !ok || strings.Contains(nameRaw, "/") {
		return "", "", "", fmt.Errorf("repository id must be in owner/name format: %w", ErrValidation)
	}
	owner, err = ParseRepoSegment(ownerRaw)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid repository owner: %w", err)
	}
	name, err = ParseRepoSegment(nameRaw)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid repository name: %w", err)
	}
	return owner, name, owner + "/" + name, nil
}

// ParseGitHubLogin validates a GitHub account login used as a workspace owner key.
// Original casing is preserved; persistence matches logins case-insensitively.
func ParseGitHubLogin(raw string) (string, error) {
	login, err := ParseRepoSegment(raw)
	if err != nil {
		return "", fmt.Errorf("invalid github login: %w", ErrValidation)
	}
	return login, nil
}

// ParseRepoEmoji trims and validates a repository page icon/emoji.
func ParseRepoEmoji(raw string) (string, error) {
	trimmed, err := parseSingleLineText(raw, "emoji")
	if err != nil {
		return "", err
	}
	if len(trimmed) > MaxRepoEmojiBytes {
		return "", fmt.Errorf("emoji exceeds max byte length %d: %w", MaxRepoEmojiBytes, ErrValidation)
	}
	return trimmed, nil
}

// ParseRepoDescription trims and validates a single-line repository page description.
func ParseRepoDescription(raw string) (string, error) {
	trimmed, err := parseSingleLineText(raw, "description")
	if err != nil {
		return "", err
	}
	if utf8.RuneCountInString(trimmed) > MaxRepoDescriptionRunes {
		return "", fmt.Errorf("description exceeds max length %d: %w", MaxRepoDescriptionRunes, ErrValidation)
	}
	return trimmed, nil
}

// NormalizeEnvList validates, trims, and case-insensitively deduplicates development environment labels.
func NormalizeEnvList(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	if len(raw) > MaxRepoEnvItems {
		return nil, fmt.Errorf("env exceeds max item count %d: %w", MaxRepoEnvItems, ErrValidation)
	}
	result := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))

	for _, item := range raw {
		trimmed, err := parseSingleLineText(item, "env item")
		if err != nil {
			return nil, err
		}
		if utf8.RuneCountInString(trimmed) > MaxRepoEnvItemRunes {
			return nil, fmt.Errorf("env item exceeds max length %d: %w", MaxRepoEnvItemRunes, ErrValidation)
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, trimmed)
	}
	return slices.Clip(result), nil
}

// NewRepoPage validates inputs and constructs a RepoPage ready for persistence.
func NewRepoPage(id, emoji, description string, env []string) (RepoPage, error) {
	owner, name, canonicalID, err := ParseRepoID(id)
	if err != nil {
		return RepoPage{}, err
	}
	parsedEmoji, err := ParseRepoEmoji(emoji)
	if err != nil {
		return RepoPage{}, err
	}
	parsedDesc, err := ParseRepoDescription(description)
	if err != nil {
		return RepoPage{}, err
	}
	normalizedEnv, err := NormalizeEnvList(env)
	if err != nil {
		return RepoPage{}, err
	}
	return RepoPage{
		ID:          canonicalID,
		Owner:       owner,
		Name:        name,
		Emoji:       parsedEmoji,
		Description: parsedDesc,
		Env:         normalizedEnv,
	}, nil
}
