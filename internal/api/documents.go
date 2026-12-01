package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

// parseID parses the document ID from the request path.
func parseID(r *http.Request) (int64, error) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid id %q: %w", raw, domain.ErrValidation)
	}
	return id, nil
}

// writeDocumentRequest is the JSON body accepted by POST and PUT.
type writeDocumentRequest struct {
	Title   string   `json:"title"`
	Content string   `json:"content"`
	Tags    []string `json:"tags"`
}

// decodeDocument reads a size-limited JSON body and validates it into a domain.Document.
func decodeDocument(w http.ResponseWriter, r *http.Request) (domain.Document, error) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024*1024) // 1MB limit

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var req writeDocumentRequest
	var mbe *http.MaxBytesError
	if err := dec.Decode(&req); err != nil {
		if errors.As(err, &mbe) {
			return domain.Document{}, fmt.Errorf("request body too large: %w", err)
		}
		return domain.Document{}, fmt.Errorf("invalid JSON body: %v: %w", err, domain.ErrValidation)
	}
	return domain.NewDocument(req.Title, req.Content, req.Tags)
}

// GetDocument handles GET /api/v1/documents/{id}
func GetDocument(rd Reader, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := parseID(r)
		if err != nil {
			writeError(w, logger, err)
			return
		}

		doc, err := rd.Get(r.Context(), id)
		if err != nil {
			writeError(w, logger, err)
			return
		}
		writeJSON(w, http.StatusOK, doc)
	}
}

// ListDocuments handles GET /api/v1/documents?tags=a,b (AND filter).
func ListDocuments(rd Reader, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("tags")
		sel, err := domain.ParseTagSelector(query)
		if err != nil {
			writeError(w, logger, err)
			return
		}

		metas, err := rd.List(r.Context(), sel)
		if err != nil {
			writeError(w, logger, err)
			return
		}

		if metas == nil {
			metas = []domain.Metadata{}
		}
		writeJSON(w, http.StatusOK, metas)
	}
}

// CreateDocument handles POST /api/v1/documents -> 201 + created document.
func CreateDocument(wr Writer, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		doc, err := decodeDocument(w, r)
		if err != nil {
			writeError(w, logger, err)
			return
		}

		doc, err = wr.Create(r.Context(), doc)
		if err != nil {
			writeError(w, logger, err)
			return
		}
		writeJSON(w, http.StatusCreated, doc)
	}
}

// UpdateDocument handles PUT /api/v1/documents/{id} -> 200 + updated document.
func UpdateDocument(wr Writer, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := parseID(r)
		if err != nil {
			writeError(w, logger, err)
			return
		}

		doc, err := decodeDocument(w, r)
		if err != nil {
			writeError(w, logger, err)
			return
		}

		doc, err = wr.Update(r.Context(), id, doc)
		if err != nil {
			writeError(w, logger, err)
			return
		}
		writeJSON(w, http.StatusOK, doc)
	}
}

// DeleteDocument handles DELETE /api/v1/documents/{id} -> 204.
func DeleteDocument(wr Writer, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := parseID(r)
		if err != nil {
			writeError(w, logger, err)
			return
		}

		if err := wr.Delete(r.Context(), id); err != nil {
			writeError(w, logger, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
