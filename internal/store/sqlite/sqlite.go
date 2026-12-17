package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

const (
	// timestampLayout uses fixed 9-digit UTC nanoseconds so lexicographical SQL ORDER BY
	// matches chronological order while remaining valid RFC3339Nano.
	timestampLayout = "2006-01-02T15:04:05.000000000Z"

	// tagBatchChunkSize caps SQL IN-clause placeholders well below SQLite's variable limit.
	tagBatchChunkSize = 500

	busyTimeoutMillis = 5000
)

const schemaDDL = `
CREATE TABLE IF NOT EXISTS documents (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	title      TEXT NOT NULL,
	content    TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS tags (
	id   INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE
);

CREATE TABLE IF NOT EXISTS document_tags (
	document_id INTEGER NOT NULL REFERENCES documents(id) ON DELETE CASCADE,
	tag_id      INTEGER NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
	PRIMARY KEY (document_id, tag_id)
);

CREATE INDEX IF NOT EXISTS idx_documents_updated_at
	ON documents (updated_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_document_tags_tag_id
	ON document_tags (tag_id, document_id);

CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	email         TEXT NOT NULL UNIQUE,
	name          TEXT NOT NULL,
	password_hash TEXT NOT NULL,
	role          TEXT NOT NULL CHECK (role IN ('member', 'admin')),
	provider      TEXT NOT NULL DEFAULT 'email',
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS repo_pages (
	id          TEXT PRIMARY KEY COLLATE NOCASE,
	owner       TEXT NOT NULL,
	name        TEXT NOT NULL,
	emoji       TEXT NOT NULL,
	description TEXT NOT NULL,
	env_json    TEXT NOT NULL,
	created_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS workspace_repos (
	github_login TEXT NOT NULL COLLATE NOCASE,
	repo_id      TEXT NOT NULL COLLATE NOCASE REFERENCES repo_pages(id) ON DELETE CASCADE,
	added_at     TEXT NOT NULL,
	PRIMARY KEY (github_login, repo_id)
);

CREATE INDEX IF NOT EXISTS idx_workspace_repos_login_added
	ON workspace_repos (github_login COLLATE NOCASE, added_at ASC, repo_id ASC);
`

// Compile-time assertion that *Store satisfies api.Store.
var _ api.Store = (*Store)(nil)

// Store implements api.Store backed by Pure-Go SQLite.
type Store struct {
	db *sql.DB
}

// Open initializes a SQLite-backed Store at dbPath, applies required PRAGMAs,
// runs idempotent schema initialization, and verifies connectivity with Ping.
func Open(ctx context.Context, dbPath string) (*Store, error) {
	trimmed := strings.TrimSpace(dbPath)
	if trimmed == "" {
		return nil, fmt.Errorf("open sqlite store: db path must not be empty")
	}

	isMemory := trimmed == ":memory:"
	if !isMemory {
		dir := filepath.Dir(trimmed)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create sqlite parent directory %q: %w", dir, err)
		}
	}

	dsn := buildDSN(trimmed, isMemory)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite driver: %w", err)
	}

	// Serialize access within this single-container process to prevent SQLITE_BUSY.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := initializeDB(ctx, db, isMemory); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{db: db}, nil
}

func buildDSN(dbPath string, isMemory bool) string {
	params := url.Values{}
	params.Add("_pragma", "foreign_keys(1)")
	params.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeoutMillis))
	if !isMemory {
		params.Add("_pragma", "journal_mode(WAL)")
	}

	u := url.URL{
		Scheme:   "file",
		OmitHost: true,
		RawQuery: params.Encode(),
	}
	if isMemory {
		u.Opaque = ":memory:"
	} else {
		u.Path = filepath.ToSlash(dbPath)
	}
	return u.String()
}

func initializeDB(ctx context.Context, db *sql.DB, isMemory bool) error {
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping sqlite database: %w", err)
	}

	pragmas := []string{
		"PRAGMA foreign_keys = ON",
		fmt.Sprintf("PRAGMA busy_timeout = %d", busyTimeoutMillis),
	}
	for _, stmt := range pragmas {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("apply %s: %w", stmt, err)
		}
	}

	if !isMemory {
		var mode string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode); err != nil {
			return fmt.Errorf("apply PRAGMA journal_mode = WAL: %w", err)
		}
		if !strings.EqualFold(mode, "wal") {
			return fmt.Errorf("enable WAL mode: got journal_mode %q, want %q", mode, "wal")
		}
	}

	if _, err := db.ExecContext(ctx, schemaDDL); err != nil {
		return fmt.Errorf("initialize sqlite schema: %w", err)
	}
	return nil
}

// Close releases the underlying database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("close sqlite store: %w", err)
	}
	return nil
}

// Ping checks whether the SQLite database connection is alive and ready.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("sqlite ping: %w", err)
	}
	return nil
}

// Create persists a new post-mortem document and its tags atomically.
func (s *Store) Create(ctx context.Context, doc domain.Document) (domain.Document, error) {
	validated, err := validateForWrite(doc)
	if err != nil {
		return domain.Document{}, err
	}

	now := time.Now().UTC().Round(0)
	nowStr := now.Format(timestampLayout)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Document{}, fmt.Errorf("begin create transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(
		ctx,
		"INSERT INTO documents (title, content, created_at, updated_at) VALUES (?, ?, ?, ?)",
		validated.Title,
		validated.Content,
		nowStr,
		nowStr,
	)
	if err != nil {
		return domain.Document{}, fmt.Errorf("insert document: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return domain.Document{}, fmt.Errorf("read inserted document id: %w", err)
	}

	if err := attachTags(ctx, tx, id, validated.Tags); err != nil {
		return domain.Document{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Document{}, fmt.Errorf("commit create transaction: %w", err)
	}

	validated.ID = id
	validated.CreatedAt = now
	validated.UpdatedAt = now
	return validated, nil
}

// Get retrieves a single document and its sorted tags by ID.
func (s *Store) Get(ctx context.Context, id int64) (domain.Document, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return domain.Document{}, fmt.Errorf("begin get transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		doc        domain.Document
		createdRaw string
		updatedRaw string
	)
	err = tx.QueryRowContext(
		ctx,
		"SELECT id, title, content, created_at, updated_at FROM documents WHERE id = ?",
		id,
	).Scan(&doc.ID, &doc.Title, &doc.Content, &createdRaw, &updatedRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Document{}, fmt.Errorf("document %d: %w", id, domain.ErrNotFound)
		}
		return domain.Document{}, fmt.Errorf("query document %d: %w", id, err)
	}

	createdAt, err := parseTimestamp(createdRaw)
	if err != nil {
		return domain.Document{}, fmt.Errorf("parse created_at for document %d: %w", id, err)
	}
	updatedAt, err := parseTimestamp(updatedRaw)
	if err != nil {
		return domain.Document{}, fmt.Errorf("parse updated_at for document %d: %w", id, err)
	}
	doc.CreatedAt = createdAt
	doc.UpdatedAt = updatedAt

	tags, err := loadDocumentTags(ctx, tx, id)
	if err != nil {
		return domain.Document{}, err
	}
	doc.Tags = tags

	return doc, nil
}

// List returns document metadata matching all tags in sel (logical AND), ordered by most recently updated.
// It uses a 2-step batch query to avoid N+1 queries and GROUP_CONCAT parsing.
func (s *Store) List(ctx context.Context, sel domain.TagSelector) ([]domain.Metadata, error) {
	if !sel.IsEmpty() && len(sel.Tags()) > tagBatchChunkSize {
		return nil, fmt.Errorf("tag selector exceeds max filter count %d: %w", tagBatchChunkSize, domain.ErrValidation)
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin list transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	metas, ids, err := queryMatchingMetadata(ctx, tx, sel)
	if err != nil {
		return nil, err
	}
	if len(metas) == 0 {
		return []domain.Metadata{}, nil
	}

	tagsByDoc, err := loadTagsByDocumentIDs(ctx, tx, ids)
	if err != nil {
		return nil, err
	}

	for i := range metas {
		tags := tagsByDoc[metas[i].ID]
		if tags == nil {
			tags = []domain.Tag{}
		}
		metas[i].Tags = tags
	}
	return metas, nil
}

// Update replaces an existing document's title, content, and tag associations atomically.
func (s *Store) Update(ctx context.Context, id int64, doc domain.Document) (domain.Document, error) {
	validated, err := validateForWrite(doc)
	if err != nil {
		return domain.Document{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Document{}, fmt.Errorf("begin update transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var createdRaw string
	err = tx.QueryRowContext(
		ctx,
		"SELECT created_at FROM documents WHERE id = ?",
		id,
	).Scan(&createdRaw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.Document{}, fmt.Errorf("document %d: %w", id, domain.ErrNotFound)
		}
		return domain.Document{}, fmt.Errorf("lookup document %d: %w", id, err)
	}

	createdAt, err := parseTimestamp(createdRaw)
	if err != nil {
		return domain.Document{}, fmt.Errorf("parse created_at for document %d: %w", id, err)
	}

	now := time.Now().UTC().Round(0)
	nowStr := now.Format(timestampLayout)

	if _, err := tx.ExecContext(
		ctx,
		"UPDATE documents SET title = ?, content = ?, updated_at = ? WHERE id = ?",
		validated.Title,
		validated.Content,
		nowStr,
		id,
	); err != nil {
		return domain.Document{}, fmt.Errorf("update document %d: %w", id, err)
	}

	if _, err := tx.ExecContext(ctx, "DELETE FROM document_tags WHERE document_id = ?", id); err != nil {
		return domain.Document{}, fmt.Errorf("clear tags for document %d: %w", id, err)
	}

	if err := attachTags(ctx, tx, id, validated.Tags); err != nil {
		return domain.Document{}, err
	}

	if err := tx.Commit(); err != nil {
		return domain.Document{}, fmt.Errorf("commit update transaction: %w", err)
	}

	validated.ID = id
	validated.CreatedAt = createdAt
	validated.UpdatedAt = now
	return validated, nil
}

// Delete removes a document by ID. Tag associations are removed via ON DELETE CASCADE.
func (s *Store) Delete(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, "DELETE FROM documents WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete document %d: %w", id, err)
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("read deleted row count for document %d: %w", id, err)
	}
	if affected == 0 {
		return fmt.Errorf("document %d: %w", id, domain.ErrNotFound)
	}
	return nil
}

// ListTags returns all registered tags in the tags table in lexicographical order.
func (s *Store) ListTags(ctx context.Context) ([]domain.Tag, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT name FROM tags ORDER BY name ASC")
	if err != nil {
		return nil, fmt.Errorf("query tags: %w", err)
	}
	defer func() { _ = rows.Close() }()

	tags := []domain.Tag{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan tag: %w", err)
		}
		tags = append(tags, domain.Tag(name))
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tags: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close tags rows: %w", err)
	}
	return tags, nil
}

func validateForWrite(doc domain.Document) (domain.Document, error) {
	rawTags := make([]string, len(doc.Tags))
	for i, tag := range doc.Tags {
		rawTags[i] = string(tag)
	}
	return domain.NewDocument(doc.Title, doc.Content, rawTags)
}

func attachTags(ctx context.Context, tx *sql.Tx, docID int64, tags []domain.Tag) error {
	for _, tag := range tags {
		name := string(tag)
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO tags (name) VALUES (?)", name); err != nil {
			return fmt.Errorf("upsert tag %q: %w", name, err)
		}

		var tagID int64
		if err := tx.QueryRowContext(ctx, "SELECT id FROM tags WHERE name = ?", name).Scan(&tagID); err != nil {
			return fmt.Errorf("select tag id %q: %w", name, err)
		}

		if _, err := tx.ExecContext(
			ctx,
			"INSERT OR IGNORE INTO document_tags (document_id, tag_id) VALUES (?, ?)",
			docID,
			tagID,
		); err != nil {
			return fmt.Errorf("link document %d to tag %q: %w", docID, name, err)
		}
	}
	return nil
}

func loadDocumentTags(ctx context.Context, tx *sql.Tx, docID int64) ([]domain.Tag, error) {
	rows, err := tx.QueryContext(
		ctx,
		`SELECT t.name
		 FROM tags t
		 JOIN document_tags dt ON dt.tag_id = t.id
		 WHERE dt.document_id = ?
		 ORDER BY t.name ASC`,
		docID,
	)
	if err != nil {
		return nil, fmt.Errorf("query tags for document %d: %w", docID, err)
	}
	defer func() { _ = rows.Close() }()

	tags := []domain.Tag{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("scan tag for document %d: %w", docID, err)
		}
		tags = append(tags, domain.Tag(name))
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tags for document %d: %w", docID, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close tag rows for document %d: %w", docID, err)
	}
	return tags, nil
}

func queryMatchingMetadata(ctx context.Context, tx *sql.Tx, sel domain.TagSelector) ([]domain.Metadata, []int64, error) {
	var (
		rows *sql.Rows
		err  error
	)

	if sel.IsEmpty() {
		rows, err = tx.QueryContext(
			ctx,
			`SELECT id, title, created_at, updated_at
			 FROM documents
			 ORDER BY updated_at DESC, id DESC`,
		)
	} else {
		filterTags := sel.Tags()
		args := make([]any, 0, len(filterTags)+1)
		for _, tag := range filterTags {
			args = append(args, string(tag))
		}
		args = append(args, len(filterTags))

		query := fmt.Sprintf(
			`SELECT d.id, d.title, d.created_at, d.updated_at
			 FROM documents d
			 JOIN document_tags dt ON dt.document_id = d.id
			 JOIN tags t ON t.id = dt.tag_id
			 WHERE t.name IN (%s)
			 GROUP BY d.id, d.title, d.created_at, d.updated_at
			 HAVING COUNT(DISTINCT t.name) = ?
			 ORDER BY d.updated_at DESC, d.id DESC`,
			placeholders(len(filterTags)),
		)
		rows, err = tx.QueryContext(ctx, query, args...)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("query document metadata: %w", err)
	}
	defer func() { _ = rows.Close() }()

	metas := []domain.Metadata{}
	ids := []int64{}
	for rows.Next() {
		var (
			meta       domain.Metadata
			createdRaw string
			updatedRaw string
		)
		if err := rows.Scan(&meta.ID, &meta.Title, &createdRaw, &updatedRaw); err != nil {
			return nil, nil, fmt.Errorf("scan document metadata: %w", err)
		}

		createdAt, err := parseTimestamp(createdRaw)
		if err != nil {
			return nil, nil, fmt.Errorf("parse created_at for document %d: %w", meta.ID, err)
		}
		updatedAt, err := parseTimestamp(updatedRaw)
		if err != nil {
			return nil, nil, fmt.Errorf("parse updated_at for document %d: %w", meta.ID, err)
		}
		meta.CreatedAt = createdAt
		meta.UpdatedAt = updatedAt

		metas = append(metas, meta)
		ids = append(ids, meta.ID)
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate document metadata: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, nil, fmt.Errorf("close document metadata rows: %w", err)
	}
	return metas, ids, nil
}

func loadTagsByDocumentIDs(ctx context.Context, tx *sql.Tx, ids []int64) (map[int64][]domain.Tag, error) {
	result := make(map[int64][]domain.Tag, len(ids))

	for chunk := range slices.Chunk(ids, tagBatchChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}

		query := fmt.Sprintf(
			`SELECT dt.document_id, t.name
			 FROM document_tags dt
			 JOIN tags t ON t.id = dt.tag_id
			 WHERE dt.document_id IN (%s)
			 ORDER BY dt.document_id ASC, t.name ASC`,
			placeholders(len(chunk)),
		)

		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("batch query document tags: %w", err)
		}

		for rows.Next() {
			var (
				docID int64
				name  string
			)
			if err := rows.Scan(&docID, &name); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan batch document tag: %w", err)
			}
			result[docID] = append(result[docID], domain.Tag(name))
		}

		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate batch document tags: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("close batch document tag rows: %w", err)
		}
	}

	return result, nil
}

func parseTimestamp(raw string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, raw)
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}
