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

func TestSentinelErrorsDistinct(t *testing.T) {
	if errors.Is(domain.ErrNotFound, domain.ErrValidation) {
		t.Fatal("ErrNotFound must not match ErrValidation")
	}
	if errors.Is(domain.ErrValidation, domain.ErrNotFound) {
		t.Fatal("ErrValidation must not match ErrNotFound")
	}
}

func TestParseTag(t *testing.T) {
	maxLenTag := strings.Repeat("a", domain.MaxTagLength)
	tooLongTag := strings.Repeat("a", domain.MaxTagLength+1)

	tests := []struct {
		name    string
		raw     string
		want    domain.Tag
		wantErr error
	}{
		{name: "simple lowercase", raw: "db", want: "db"},
		{name: "digits and hyphen", raw: "k8s-v1-28", want: "k8s-v1-28"},
		{name: "single character", raw: "a", want: "a"},
		{name: "single digit", raw: "9", want: "9"},
		{name: "trim and lowercase", raw: "  DB-Timeout \t\n", want: "db-timeout"},
		{name: "exact max length", raw: maxLenTag, want: domain.Tag(maxLenTag)},
		{name: "empty string", raw: "", wantErr: domain.ErrValidation},
		{name: "whitespace only", raw: "   \t\n ", wantErr: domain.ErrValidation},
		{name: "leading hyphen", raw: "-db", wantErr: domain.ErrValidation},
		{name: "trailing hyphen", raw: "db-", wantErr: domain.ErrValidation},
		{name: "only hyphen", raw: "-", wantErr: domain.ErrValidation},
		{name: "underscore disallowed", raw: "db_timeout", wantErr: domain.ErrValidation},
		{name: "internal space disallowed", raw: "db timeout", wantErr: domain.ErrValidation},
		{name: "slash disallowed", raw: "db/timeout", wantErr: domain.ErrValidation},
		{name: "dot disallowed", raw: "db.timeout", wantErr: domain.ErrValidation},
		{name: "non-ascii disallowed", raw: "장애-분석", wantErr: domain.ErrValidation},
		{name: "exceeds max length", raw: tooLongTag, wantErr: domain.ErrValidation},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := domain.ParseTag(tc.raw)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseTag(%q) error = %v, want errors.Is(_, %v)", tc.raw, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseTag(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("ParseTag(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestParseTagSelector(t *testing.T) {
	tests := []struct {
		name      string
		raw       string
		wantEmpty bool
		wantTags  []domain.Tag
		wantErr   error
	}{
		{
			name:      "empty string means match all",
			raw:       "",
			wantEmpty: true,
		},
		{
			name:      "whitespace only means match all",
			raw:       "   \t ",
			wantEmpty: true,
		},
		{
			name:     "single tag normalized",
			raw:      " DB ",
			wantTags: []domain.Tag{"db"},
		},
		{
			name:     "multiple tags normalized deduplicated sorted",
			raw:      "Timeout, db, AUTH, DB, timeout",
			wantTags: []domain.Tag{"auth", "db", "timeout"},
		},
		{
			name:    "single comma rejected",
			raw:     ",",
			wantErr: domain.ErrValidation,
		},
		{
			name:    "empty middle segment rejected",
			raw:     "db,,timeout",
			wantErr: domain.ErrValidation,
		},
		{
			name:    "trailing comma rejected",
			raw:     "db,",
			wantErr: domain.ErrValidation,
		},
		{
			name:    "invalid tag rejected",
			raw:     "db,invalid_tag",
			wantErr: domain.ErrValidation,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sel, err := domain.ParseTagSelector(tc.raw)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ParseTagSelector(%q) error = %v, want errors.Is(_, %v)", tc.raw, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseTagSelector(%q) unexpected error: %v", tc.raw, err)
			}
			if sel.IsEmpty() != tc.wantEmpty {
				t.Fatalf("IsEmpty() = %v, want %v", sel.IsEmpty(), tc.wantEmpty)
			}
			if !slices.Equal(sel.Tags(), tc.wantTags) {
				t.Fatalf("Tags() = %v, want %v", sel.Tags(), tc.wantTags)
			}
		})
	}
}

func TestNewTagSelector(t *testing.T) {
	tests := []struct {
		name      string
		rawTags   []string
		wantEmpty bool
		wantTags  []domain.Tag
		wantErr   error
	}{
		{
			name:      "nil slice means match all",
			rawTags:   nil,
			wantEmpty: true,
		},
		{
			name:      "empty slice means match all",
			rawTags:   []string{},
			wantEmpty: true,
		},
		{
			name:     "normalized deduplicated sorted",
			rawTags:  []string{"Zebra", "alpha", "  ALPHA "},
			wantTags: []domain.Tag{"alpha", "zebra"},
		},
		{
			name:    "invalid element rejected",
			rawTags: []string{"db", "bad tag"},
			wantErr: domain.ErrValidation,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sel, err := domain.NewTagSelector(tc.rawTags)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("NewTagSelector(%v) error = %v, want errors.Is(_, %v)", tc.rawTags, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewTagSelector(%v) unexpected error: %v", tc.rawTags, err)
			}
			if sel.IsEmpty() != tc.wantEmpty {
				t.Fatalf("IsEmpty() = %v, want %v", sel.IsEmpty(), tc.wantEmpty)
			}
			if !slices.Equal(sel.Tags(), tc.wantTags) {
				t.Fatalf("Tags() = %v, want %v", sel.Tags(), tc.wantTags)
			}
		})
	}
}

func TestTagSelectorImmutability(t *testing.T) {
	sel, err := domain.ParseTagSelector("timeout,db")
	if err != nil {
		t.Fatalf("ParseTagSelector unexpected error: %v", err)
	}

	tags := sel.Tags()
	tags[0] = "mutated"
	_ = append(tags, "extra")

	want := []domain.Tag{"db", "timeout"}
	if got := sel.Tags(); !slices.Equal(got, want) {
		t.Fatalf("selector mutated externally: got %v, want %v", got, want)
	}
}

func TestNewDocument(t *testing.T) {
	tests := []struct {
		name        string
		title       string
		content     string
		rawTags     []string
		wantTitle   string
		wantContent string
		wantTags    []domain.Tag
		wantErr     error
	}{
		{
			name:        "valid document normalizes title and tags",
			title:       "  PostgreSQL Connection Pool Exhaustion  ",
			content:     "# Summary\nPool saturated during failover.\n",
			rawTags:     []string{" Timeout ", "DB", "db", "postgres-16"},
			wantTitle:   "PostgreSQL Connection Pool Exhaustion",
			wantContent: "# Summary\nPool saturated during failover.\n",
			wantTags:    []domain.Tag{"db", "postgres-16", "timeout"},
		},
		{
			name:    "empty title rejected",
			title:   "",
			content: "# Incident",
			rawTags: []string{"db"},
			wantErr: domain.ErrValidation,
		},
		{
			name:    "whitespace title rejected",
			title:   "   \t\n ",
			content: "# Incident",
			rawTags: []string{"db"},
			wantErr: domain.ErrValidation,
		},
		{
			name:    "empty content rejected",
			title:   "DB Outage",
			content: "",
			rawTags: []string{"db"},
			wantErr: domain.ErrValidation,
		},
		{
			name:    "whitespace content rejected",
			title:   "DB Outage",
			content: "  \n\t ",
			rawTags: []string{"db"},
			wantErr: domain.ErrValidation,
		},
		{
			name:    "nil tags rejected",
			title:   "DB Outage",
			content: "# Incident",
			rawTags: nil,
			wantErr: domain.ErrValidation,
		},
		{
			name:    "empty tags rejected",
			title:   "DB Outage",
			content: "# Incident",
			rawTags: []string{},
			wantErr: domain.ErrValidation,
		},
		{
			name:    "invalid tag rejected",
			title:   "DB Outage",
			content: "# Incident",
			rawTags: []string{"db", "-bad"},
			wantErr: domain.ErrValidation,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := domain.NewDocument(tc.title, tc.content, tc.rawTags)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("NewDocument() error = %v, want errors.Is(_, %v)", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewDocument() unexpected error: %v", err)
			}
			if doc.Title != tc.wantTitle {
				t.Fatalf("Title = %q, want %q", doc.Title, tc.wantTitle)
			}
			if doc.Content != tc.wantContent {
				t.Fatalf("Content = %q, want %q", doc.Content, tc.wantContent)
			}
			if !slices.Equal(doc.Tags, tc.wantTags) {
				t.Fatalf("Tags = %v, want %v", doc.Tags, tc.wantTags)
			}
		})
	}
}

func TestDocumentJSONSerialization(t *testing.T) {
	doc, err := domain.NewDocument("API Latency Spike", "# Root Cause", []string{"api", "latency"})
	if err != nil {
		t.Fatalf("NewDocument() unexpected error: %v", err)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	doc.ID = 42
	doc.CreatedAt = now
	doc.UpdatedAt = now

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("json.Marshal(doc) error: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}

	expectedKeys := []string{"id", "title", "tags", "createdAt", "updatedAt", "content"}
	for _, key := range expectedKeys {
		if _, ok := decoded[key]; !ok {
			t.Errorf("expected JSON key %q not found in %s", key, string(raw))
		}
	}
	if len(decoded) != len(expectedKeys) {
		t.Errorf("unexpected JSON key count: got %d (%s), want %d", len(decoded), string(raw), len(expectedKeys))
	}
}
