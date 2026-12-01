package api

import (
	"context"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

// Reader defines read-only storage operations for post-mortem documents and tags.
type Reader interface {
	Get(ctx context.Context, id int64) (domain.Document, error)
	List(ctx context.Context, sel domain.TagSelector) ([]domain.Metadata, error)
	ListTags(ctx context.Context) ([]domain.Tag, error)
}

// Writer defines mutating storage operations for post-mortem documents.
type Writer interface {
	Create(ctx context.Context, doc domain.Document) (domain.Document, error)
	Update(ctx context.Context, id int64, doc domain.Document) (domain.Document, error)
	Delete(ctx context.Context, id int64) error
}

// Pinger checks whether the backing storage is reachable and ready.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Store composes all storage capabilities required by the API layer.
type Store interface {
	Reader
	Writer
	Pinger
}
