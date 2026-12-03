package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
	"github.com/PNU-IoT-Term/Backend/internal/store/sqlite"
)

func openTestStore(t *testing.T) (*sqlite.Store, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "nested", "postmortem.db")
	store, err := sqlite.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("Open(%q) unexpected error: %v", dbPath, err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() unexpected error: %v", err)
		}
	})
	return store, dbPath
}

func mustNewDocument(t *testing.T, title, content string, tags []string) domain.Document {
	t.Helper()
	doc, err := domain.NewDocument(title, content, tags)
	if err != nil {
		t.Fatalf("NewDocument(%q) unexpected error: %v", title, err)
	}
	return doc
}

func mustParseSelector(t *testing.T, raw string) domain.TagSelector {
	t.Helper()
	sel, err := domain.ParseTagSelector(raw)
	if err != nil {
		t.Fatalf("ParseTagSelector(%q) unexpected error: %v", raw, err)
	}
	return sel
}

func TestOpenPragmasAndPersistence(t *testing.T) {
	store, dbPath := openTestStore(t)
	ctx := context.Background()

	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping() unexpected error: %v", err)
	}

	created, err := store.Create(ctx, mustNewDocument(t, "OOM Incident", "# Root Cause", []string{"k8s", "oom"}))
	if err != nil {
		t.Fatalf("Create() unexpected error: %v", err)
	}

	if err := store.Close(); err != nil {
		t.Fatalf("Close() unexpected error: %v", err)
	}
	if err := store.Ping(ctx); err == nil {
		t.Fatal("Ping() after Close() expected error, got nil")
	}

	// Verify WAL journal mode was persisted on the file database and data survives reopen.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("raw sql.Open() unexpected error: %v", err)
	}
	defer func() { _ = rawDB.Close() }()

	var journalMode string
	if err := rawDB.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("PRAGMA journal_mode query failed: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("journal_mode = %q, want %q", journalMode, "wal")
	}

	reopened, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen Open(%q) unexpected error: %v", dbPath, err)
	}
	defer func() { _ = reopened.Close() }()

	got, err := reopened.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("reopened Get(%d) unexpected error: %v", created.ID, err)
	}
	if !reflect.DeepEqual(got, created) {
		t.Fatalf("reopened doc = %+v, want %+v", got, created)
	}
}

func TestOpenRelativePathInMemoryAndErrorPaths(t *testing.T) {
	ctx := context.Background()

	t.Run("relative file path works", func(t *testing.T) {
		t.Chdir(t.TempDir())

		store, err := sqlite.Open(ctx, filepath.Join("rel", "postmortem.db"))
		if err != nil {
			t.Fatalf("Open(relative path) unexpected error: %v", err)
		}
		defer func() { _ = store.Close() }()

		doc, err := store.Create(ctx, mustNewDocument(t, "Rel Doc", "body", []string{"rel"}))
		if err != nil {
			t.Fatalf("Create() unexpected error: %v", err)
		}
		got, err := store.Get(ctx, doc.ID)
		if err != nil {
			t.Fatalf("Get() unexpected error: %v", err)
		}
		if !reflect.DeepEqual(got, doc) {
			t.Fatalf("Get() = %+v, want %+v", got, doc)
		}
	})

	t.Run("in-memory database works", func(t *testing.T) {
		store, err := sqlite.Open(ctx, ":memory:")
		if err != nil {
			t.Fatalf("Open(:memory:) unexpected error: %v", err)
		}
		defer func() { _ = store.Close() }()

		doc, err := store.Create(ctx, mustNewDocument(t, "Mem Doc", "body", []string{"mem"}))
		if err != nil {
			t.Fatalf("Create() unexpected error: %v", err)
		}
		got, err := store.Get(ctx, doc.ID)
		if err != nil {
			t.Fatalf("Get() unexpected error: %v", err)
		}
		if !reflect.DeepEqual(got, doc) {
			t.Fatalf("Get() = %+v, want %+v", got, doc)
		}
	})

	t.Run("empty path fails", func(t *testing.T) {
		if _, err := sqlite.Open(ctx, "   "); err == nil {
			t.Fatal("Open(whitespace) expected error, got nil")
		}
	})

	t.Run("file blocking parent directory fails", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile() unexpected error: %v", err)
		}
		if _, err := sqlite.Open(ctx, filepath.Join(blocker, "postmortem.db")); err == nil {
			t.Fatal("Open() with file as parent directory expected error, got nil")
		}
	})

	t.Run("canceled context fails fast", func(t *testing.T) {
		canceledCtx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := sqlite.Open(canceledCtx, filepath.Join(t.TempDir(), "postmortem.db"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Open(canceledCtx) err = %v, want context.Canceled", err)
		}
	})
}

func TestDocumentCRUDAndCascade(t *testing.T) {
	store, dbPath := openTestStore(t)
	ctx := context.Background()

	// Create
	created, err := store.Create(ctx, mustNewDocument(t, "DB Pool Exhaustion", "# Analysis", []string{"timeout", "db"}))
	if err != nil {
		t.Fatalf("Create() unexpected error: %v", err)
	}
	if created.ID <= 0 {
		t.Fatalf("created.ID = %d, want > 0", created.ID)
	}
	if !slices.Equal(created.Tags, []domain.Tag{"db", "timeout"}) {
		t.Fatalf("created.Tags = %v, want [db timeout]", created.Tags)
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("timestamps must be set: created=%v updated=%v", created.CreatedAt, created.UpdatedAt)
	}

	// Get
	got, err := store.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get() unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, created) {
		t.Fatalf("Get() = %+v, want %+v", got, created)
	}

	// Update preserves CreatedAt, advances UpdatedAt, replaces tags.
	time.Sleep(2 * time.Millisecond)
	updated, err := store.Update(ctx, created.ID, mustNewDocument(t, "DB Pool Fixed", "# Fix", []string{"db", "pool"}))
	if err != nil {
		t.Fatalf("Update() unexpected error: %v", err)
	}
	if updated.ID != created.ID {
		t.Fatalf("updated.ID = %d, want %d", updated.ID, created.ID)
	}
	if updated.Title != "DB Pool Fixed" || updated.Content != "# Fix" {
		t.Fatalf("Update() = %+v, unexpected fields", updated)
	}
	if !slices.Equal(updated.Tags, []domain.Tag{"db", "pool"}) {
		t.Fatalf("updated.Tags = %v, want [db pool]", updated.Tags)
	}
	if !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Fatalf("updated.CreatedAt = %v, want preserved %v", updated.CreatedAt, created.CreatedAt)
	}
	if !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("updated.UpdatedAt = %v, want after %v", updated.UpdatedAt, created.UpdatedAt)
	}

	// Re-read from SQLite after Update to verify persisted state and removed old tag association.
	persisted, err := store.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get() after Update() unexpected error: %v", err)
	}
	if !reflect.DeepEqual(persisted, updated) {
		t.Fatalf("persisted doc after Update = %+v, want %+v", persisted, updated)
	}

	// Delete removes document and cascades document_tags rows.
	if err := store.Delete(ctx, created.ID); err != nil {
		t.Fatalf("Delete() unexpected error: %v", err)
	}

	if _, err := store.Get(ctx, created.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Get() after Delete() err = %v, want ErrNotFound", err)
	}

	// Verify ON DELETE CASCADE cleaned document_tags while tags table retains registered tags (Option B).
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("raw sql.Open() unexpected error: %v", err)
	}
	defer func() { _ = rawDB.Close() }()

	var linkCount int
	if err := rawDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM document_tags WHERE document_id = ?", created.ID).Scan(&linkCount); err != nil {
		t.Fatalf("count document_tags failed: %v", err)
	}
	if linkCount != 0 {
		t.Fatalf("document_tags count after cascade = %d, want 0", linkCount)
	}

	tags, err := store.ListTags(ctx)
	if err != nil {
		t.Fatalf("ListTags() unexpected error: %v", err)
	}
	wantTags := []domain.Tag{"db", "pool", "timeout"}
	if !slices.Equal(tags, wantTags) {
		t.Fatalf("ListTags() = %v, want %v (Option B retains all registered tags)", tags, wantTags)
	}
}

func TestNotFoundValidationAndCanceledContextErrors(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()

	if _, err := store.Get(ctx, 999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Get(999) err = %v, want ErrNotFound", err)
	}
	if _, err := store.Update(ctx, 999, mustNewDocument(t, "T", "C", []string{"db"})); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Update(999) err = %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, 999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Delete(999) err = %v, want ErrNotFound", err)
	}

	// Defensive validation if caller bypasses domain.NewDocument.
	if _, err := store.Create(ctx, domain.Document{Metadata: domain.Metadata{Title: "No Tags"}, Content: "body"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Create(no tags) err = %v, want ErrValidation", err)
	}

	// Invalid update against an existing document must leave the stored document untouched.
	existing, err := store.Create(ctx, mustNewDocument(t, "Keep Me", "# unchanged", []string{"db"}))
	if err != nil {
		t.Fatalf("Create(existing) unexpected error: %v", err)
	}
	if _, err := store.Update(ctx, existing.ID, domain.Document{Metadata: domain.Metadata{Title: ""}, Content: "body"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("Update(empty title) err = %v, want ErrValidation", err)
	}
	afterFailedUpdate, err := store.Get(ctx, existing.ID)
	if err != nil {
		t.Fatalf("Get(existing) unexpected error: %v", err)
	}
	if !reflect.DeepEqual(afterFailedUpdate, existing) {
		t.Fatalf("existing doc mutated after failed update: got %+v, want %+v", afterFailedUpdate, existing)
	}

	// Oversized tag selector fails fast with ErrValidation.
	manyRawTags := make([]string, 501)
	for i := range manyRawTags {
		manyRawTags[i] = fmt.Sprintf("tag-%d", i)
	}
	oversizedSel, err := domain.NewTagSelector(manyRawTags)
	if err != nil {
		t.Fatalf("NewTagSelector(501) unexpected error: %v", err)
	}
	if _, err := store.List(ctx, oversizedSel); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("List(501 tags) err = %v, want ErrValidation", err)
	}

	// Canceled context fails fast on CRUD operations.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.Create(canceledCtx, mustNewDocument(t, "Canceled", "body", []string{"db"})); !errors.Is(err, context.Canceled) {
		t.Fatalf("Create(canceledCtx) err = %v, want context.Canceled", err)
	}
	if _, err := store.Get(canceledCtx, existing.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get(canceledCtx) err = %v, want context.Canceled", err)
	}
}

func TestListFilteringAndOrdering(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()

	// Empty store returns non-nil empty slice.
	emptyList, err := store.List(ctx, mustParseSelector(t, ""))
	if err != nil {
		t.Fatalf("List(empty store) unexpected error: %v", err)
	}
	if emptyList == nil || len(emptyList) != 0 {
		t.Fatalf("List(empty store) = %#v, want non-nil empty slice", emptyList)
	}

	emptyTags, err := store.ListTags(ctx)
	if err != nil {
		t.Fatalf("ListTags(empty store) unexpected error: %v", err)
	}
	if emptyTags == nil || len(emptyTags) != 0 {
		t.Fatalf("ListTags(empty store) = %#v, want non-nil empty slice", emptyTags)
	}

	doc1, err := store.Create(ctx, mustNewDocument(t, "Doc 1", "body 1", []string{"db", "timeout"}))
	if err != nil {
		t.Fatalf("Create(doc1) error: %v", err)
	}
	time.Sleep(2 * time.Millisecond)

	doc2, err := store.Create(ctx, mustNewDocument(t, "Doc 2", "body 2", []string{"db", "auth", "timeout"}))
	if err != nil {
		t.Fatalf("Create(doc2) error: %v", err)
	}
	time.Sleep(2 * time.Millisecond)

	doc3, err := store.Create(ctx, mustNewDocument(t, "Doc 3", "body 3", []string{"auth", "k8s"}))
	if err != nil {
		t.Fatalf("Create(doc3) error: %v", err)
	}

	// Update doc1 so it becomes the most recently updated document.
	time.Sleep(2 * time.Millisecond)
	doc1Updated, err := store.Update(ctx, doc1.ID, mustNewDocument(t, "Doc 1 Updated", "body 1 v2", []string{"db", "timeout"}))
	if err != nil {
		t.Fatalf("Update(doc1) error: %v", err)
	}

	expectedMeta := map[int64]domain.Metadata{
		doc1Updated.ID: doc1Updated.Metadata,
		doc2.ID:        doc2.Metadata,
		doc3.ID:        doc3.Metadata,
	}

	tests := []struct {
		name     string
		selector string
		wantIDs  []int64
	}{
		{
			name:     "empty selector lists all newest updated first",
			selector: "",
			wantIDs:  []int64{doc1Updated.ID, doc3.ID, doc2.ID},
		},
		{
			name:     "single tag filter",
			selector: "auth",
			wantIDs:  []int64{doc3.ID, doc2.ID},
		},
		{
			name:     "multi-tag AND filter",
			selector: "db,timeout",
			wantIDs:  []int64{doc1Updated.ID, doc2.ID},
		},
		{
			name:     "three-tag AND filter narrows to single doc",
			selector: "timeout,auth,db",
			wantIDs:  []int64{doc2.ID},
		},
		{
			name:     "no matching intersection returns empty slice",
			selector: "db,k8s",
			wantIDs:  []int64{},
		},
		{
			name:     "unknown tag returns empty slice",
			selector: "nonexistent",
			wantIDs:  []int64{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			metas, err := store.List(ctx, mustParseSelector(t, tc.selector))
			if err != nil {
				t.Fatalf("List(%q) unexpected error: %v", tc.selector, err)
			}
			if metas == nil {
				t.Fatal("List() returned nil slice, want non-nil")
			}

			gotIDs := make([]int64, len(metas))
			for i, m := range metas {
				gotIDs[i] = m.ID
				if want, ok := expectedMeta[m.ID]; ok {
					if !reflect.DeepEqual(m, want) {
						t.Errorf("doc %d metadata = %+v, want %+v", m.ID, m, want)
					}
				}
			}
			if !slices.Equal(gotIDs, tc.wantIDs) {
				t.Fatalf("List(%q) IDs = %v, want %v", tc.selector, gotIDs, tc.wantIDs)
			}
		})
	}
}

func TestListBatchChunkingOver500Docs(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) unexpected error: %v", err)
	}
	defer func() { _ = store.Close() }()

	const totalDocs = 505
	for i := range totalDocs {
		doc := mustNewDocument(t, fmt.Sprintf("Doc %d", i), "body", []string{"batch", fmt.Sprintf("idx-%d", i)})
		if _, err := store.Create(ctx, doc); err != nil {
			t.Fatalf("Create(%d) unexpected error: %v", i, err)
		}
	}

	metas, err := store.List(ctx, mustParseSelector(t, "batch"))
	if err != nil {
		t.Fatalf("List(batch) unexpected error: %v", err)
	}
	if len(metas) != totalDocs {
		t.Fatalf("len(metas) = %d, want %d", len(metas), totalDocs)
	}
	for _, m := range metas {
		if len(m.Tags) != 2 || !slices.Contains(m.Tags, domain.Tag("batch")) {
			t.Fatalf("doc %d tags = %v, want 2 tags including 'batch'", m.ID, m.Tags)
		}
	}
}

func TestConcurrentReadWriteSafety(t *testing.T) {
	store, _ := openTestStore(t)
	ctx := context.Background()
	sel := mustParseSelector(t, "concurrent")

	const workers = 10
	const docsPerWorker = 5

	var wg sync.WaitGroup
	errCh := make(chan error, workers*docsPerWorker*2)

	for w := range workers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := range docsPerWorker {
				doc, err := domain.NewDocument(
					fmt.Sprintf("Worker %d Doc %d", workerID, i),
					"# content",
					[]string{"concurrent", fmt.Sprintf("worker-%d", workerID)},
				)
				if err != nil {
					errCh <- err
					return
				}
				if _, err := store.Create(ctx, doc); err != nil {
					errCh <- fmt.Errorf("worker %d create %d: %w", workerID, i, err)
					return
				}
				if _, err := store.List(ctx, sel); err != nil {
					errCh <- fmt.Errorf("worker %d list %d: %w", workerID, i, err)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent operation failed: %v", err)
	}

	all, err := store.List(ctx, sel)
	if err != nil {
		t.Fatalf("List(concurrent) unexpected error: %v", err)
	}
	wantTotal := workers * docsPerWorker
	if len(all) != wantTotal {
		t.Fatalf("total concurrent docs = %d, want %d", len(all), wantTotal)
	}
}
