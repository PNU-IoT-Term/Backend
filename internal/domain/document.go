package domain

import (
	"fmt"
	"strings"
	"time"
)

// Metadata holds lightweight document envelope fields used for listing and tag filtering.
type Metadata struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Tags      []Tag     `json:"tags"` // len >= 1, normalized, deduplicated, sorted
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Document combines envelope Metadata with the full Markdown payload Content.
type Document struct {
	Metadata
	Content string `json:"content"`
}

// NewDocument validates domain invariants and constructs a new Document.
// Title is trimmed and must be non-empty, Content must contain non-whitespace text,
// and rawTags must yield at least one valid normalized tag.
func NewDocument(title, content string, rawTags []string) (Document, error) {
	trimmedTitle := strings.TrimSpace(title)
	if trimmedTitle == "" {
		return Document{}, fmt.Errorf("title must not be empty: %w", ErrValidation)
	}
	if strings.TrimSpace(content) == "" {
		return Document{}, fmt.Errorf("content must not be empty: %w", ErrValidation)
	}
	tags, err := normalizeTags(rawTags)
	if err != nil {
		return Document{}, err
	}
	if len(tags) == 0 {
		return Document{}, fmt.Errorf("at least one tag is required: %w", ErrValidation)
	}

	return Document{
		Metadata: Metadata{
			Title: trimmedTitle,
			Tags:  tags,
		},
		Content: content,
	}, nil
}
