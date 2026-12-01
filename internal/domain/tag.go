package domain

import (
	"fmt"
	"slices"
	"strings"
)

// MaxTagLength is the maximum permitted length of a normalized flat keyword tag.
const MaxTagLength = 63

// Tag is a normalized, validated flat keyword tag (lowercase ASCII letters, digits, hyphens).
type Tag string

// ParseTag trims whitespace, lowercases, and validates a single flat keyword tag.
func ParseTag(raw string) (Tag, error) {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized == "" {
		return "", fmt.Errorf("tag must not be empty: %w", ErrValidation)
	}
	if len(normalized) > MaxTagLength {
		return "", fmt.Errorf("tag %q exceeds max length %d: %w", normalized, MaxTagLength, ErrValidation)
	}
	if normalized[0] == '-' || normalized[len(normalized)-1] == '-' {
		return "", fmt.Errorf("tag %q must not start or end with a hyphen: %w", normalized, ErrValidation)
	}
	for i := 0; i < len(normalized); i++ {
		if !isValidTagByte(normalized[i]) {
			return "", fmt.Errorf("tag %q contains invalid character %q: %w", normalized, normalized[i], ErrValidation)
		}
	}
	return Tag(normalized), nil
}

func isValidTagByte(b byte) bool {
	isLower := b >= 'a' && b <= 'z'
	isDigit := b >= '0' && b <= '9'
	return isLower || isDigit || b == '-'
}

func normalizeTags(rawTags []string) ([]Tag, error) {
	if len(rawTags) == 0 {
		return nil, nil
	}
	tags := make([]Tag, 0, len(rawTags))
	for _, raw := range rawTags {
		tag, err := ParseTag(raw)
		if err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	slices.Sort(tags)
	tags = slices.Compact(tags)
	return slices.Clip(tags), nil
}

// TagSelector is an immutable value object representing tag filter criteria (logical AND).
// An empty TagSelector matches all documents.
type TagSelector struct {
	tags []Tag
}

// ParseTagSelector parses a comma-separated tag filter string (e.g., "db,timeout").
// An empty or whitespace-only input produces an empty selector matching all documents.
func ParseTagSelector(raw string) (TagSelector, error) {
	if strings.TrimSpace(raw) == "" {
		return TagSelector{}, nil
	}
	parts := strings.Split(raw, ",")
	return NewTagSelector(parts)
}

// NewTagSelector builds an immutable TagSelector from raw tag strings.
// An empty slice produces an empty selector matching all documents.
func NewTagSelector(rawTags []string) (TagSelector, error) {
	if len(rawTags) == 0 {
		return TagSelector{}, nil
	}
	tags, err := normalizeTags(rawTags)
	if err != nil {
		return TagSelector{}, err
	}
	return TagSelector{tags: tags}, nil
}

// IsEmpty reports whether the selector has no tag constraints.
func (s TagSelector) IsEmpty() bool {
	return len(s.tags) == 0
}

// Tags returns a defensive copy of the normalized, deduplicated, sorted tags.
func (s TagSelector) Tags() []Tag {
	return slices.Clone(s.tags)
}
