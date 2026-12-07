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
		{name: "exact max length with outer whitespace", raw: "  " + maxLenTag + "  ", want: domain.Tag(maxLenTag)},
		{name: "empty string", raw: "", wantErr: domain.ErrValidation},
		{name: "whitespace only", raw: "   \t\n ", wantErr: domain.ErrValidation},
		{name: "leading hyphen", raw: "-db", wantErr: domain.ErrValidation},
		{name: "trailing hyphen", raw: "db-", wantErr: domain.ErrValidation},
		{name: "only hyphen", raw: "-", wantErr: domain.ErrValidation},
		{name: "underscore disallowed", raw: "db_timeout", wantErr: domain.ErrValidation},
		{name: "internal space disallowed", raw: "db timeout", wantErr: domain.ErrValidation},
		{name: "slash disallowed", raw: "db/timeout", wantErr: domain.ErrValidation},
		{name: "dot allowed", raw: "node.js", want: "node.js"},
		{name: "dot with uppercase", raw: "Go1.22", want: "go1.22"},
		{name: "non-ascii disallowed", raw: "장애-분석", wantErr: domain.ErrValidation},
		{name: "unicode kelvin fold bypass disallowed", raw: "\u212a", wantErr: domain.ErrValidation},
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

func TestParseTagErrorSanitization(t *testing.T) {
	t.Run("oversized tag error does not echo raw payload", func(t *testing.T) {
		huge := strings.Repeat("x", domain.MaxTagLength+100)
		_, err := domain.ParseTag(huge)
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("error = %v, want ErrValidation", err)
		}
		if strings.Contains(err.Error(), huge) {
			t.Fatalf("error message echoed oversized input: %q", err.Error())
		}
	})

	t.Run("non-ascii error reports decoded rune", func(t *testing.T) {
		_, err := domain.ParseTag("장애-분석")
		if !errors.Is(err, domain.ErrValidation) {
			t.Fatalf("error = %v, want ErrValidation", err)
		}
		if !strings.Contains(err.Error(), "'장'") {
			t.Fatalf("error = %q, want decoded rune '장'", err.Error())
		}
	})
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
        	name:     "dotted tags normalized deduplicated sorted",
        	raw:      "Go1.22, node.js, go1.22, NODE.JS",
        	wantTags: []domain.Tag{"go1.22", "node.js"},
		},
		{
			name:    "single comma rejected",
			raw:     ",",
			wantErr: domain.ErrValidation,
		},
		{
			name:    "leading comma rejected",
			raw:     ",db",
			wantErr: domain.ErrValidation,
		},
		{
			name:    "empty middle segment rejected",
			raw:     "db,,timeout",
			wantErr: domain.ErrValidation,
		},
		{
			name:    "whitespace middle segment rejected",
			raw:     "db,   ,timeout",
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

func TestZeroValueTagSelector(t *testing.T) {
	var sel domain.TagSelector
	if !sel.IsEmpty() {
		t.Fatal("zero-value TagSelector must report IsEmpty() == true")
	}
	if got := sel.Tags(); got != nil {
		t.Fatalf("zero-value TagSelector Tags() = %v, want nil", got)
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
			name:        "valid document normalizes title and tags while preserving markdown content",
			title:       "  PostgreSQL Connection Pool Exhaustion  ",
			content:     "    code block line\n\n# Summary\nPool saturated during failover.\n\n",
			rawTags:     []string{" Timeout ", "DB", "db", "postgres-16"},
			wantTitle:   "PostgreSQL Connection Pool Exhaustion",
			wantContent: "    code block line\n\n# Summary\nPool saturated during failover.\n\n",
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

func TestDocumentAndMetadataJSONSerialization(t *testing.T) {
	doc, err := domain.NewDocument("API Latency Spike", "# Root Cause", []string{"latency", "api"})
	if err != nil {
		t.Fatalf("NewDocument() unexpected error: %v", err)
	}
	createdAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	updatedAt := time.Date(2026, 12, 1, 12, 30, 0, 0, time.UTC)
	doc.ID = 42
	doc.CreatedAt = createdAt
	doc.UpdatedAt = updatedAt

	t.Run("Document serializes exact schema and values", func(t *testing.T) {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("json.Marshal(doc) error: %v", err)
		}

		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal error: %v", err)
		}
		if len(decoded) != 6 {
			t.Fatalf("unexpected JSON key count: got %d (%s), want 6", len(decoded), string(raw))
		}
		if decoded["id"] != float64(42) {
			t.Errorf("id = %v, want 42", decoded["id"])
		}
		if decoded["title"] != "API Latency Spike" {
			t.Errorf("title = %v, want %q", decoded["title"], "API Latency Spike")
		}
		if decoded["content"] != "# Root Cause" {
			t.Errorf("content = %v, want %q", decoded["content"], "# Root Cause")
		}
		if decoded["createdAt"] != createdAt.Format(time.RFC3339) {
			t.Errorf("createdAt = %v, want %q", decoded["createdAt"], createdAt.Format(time.RFC3339))
		}
		if decoded["updatedAt"] != updatedAt.Format(time.RFC3339) {
			t.Errorf("updatedAt = %v, want %q", decoded["updatedAt"], updatedAt.Format(time.RFC3339))
		}

		var roundTrip domain.Document
		if err := json.Unmarshal(raw, &roundTrip); err != nil {
			t.Fatalf("json.Unmarshal into Document error: %v", err)
		}
		if roundTrip.ID != doc.ID || roundTrip.Title != doc.Title || roundTrip.Content != doc.Content {
			t.Fatalf("round-trip mismatch: got %+v, want %+v", roundTrip, doc)
		}
		if !slices.Equal(roundTrip.Tags, []domain.Tag{"api", "latency"}) {
			t.Fatalf("round-trip tags = %v, want [api latency]", roundTrip.Tags)
		}
		if !roundTrip.CreatedAt.Equal(createdAt) || !roundTrip.UpdatedAt.Equal(updatedAt) {
			t.Fatalf("round-trip timestamps = (%v, %v), want (%v, %v)", roundTrip.CreatedAt, roundTrip.UpdatedAt, createdAt, updatedAt)
		}
	})

	t.Run("Metadata serializes envelope without content", func(t *testing.T) {
		raw, err := json.Marshal(doc.Metadata)
		if err != nil {
			t.Fatalf("json.Marshal(doc.Metadata) error: %v", err)
		}

		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal error: %v", err)
		}
		if len(decoded) != 5 {
			t.Fatalf("unexpected Metadata JSON key count: got %d (%s), want 5", len(decoded), string(raw))
		}
		if _, hasContent := decoded["content"]; hasContent {
			t.Fatalf("Metadata JSON must not include content field: %s", string(raw))
		}
	})
}
