package api

import (
	"log/slog"
	"net/http"
)

// Register mounts the readiness probe and all /api/v1 routes on mux.
func Register(mux *http.ServeMux, s Store, logger *slog.Logger) {
	mux.HandleFunc("GET /readyz", Readyz(s))
	mux.HandleFunc("GET /api/v1/documents", ListDocuments(s, logger))
	mux.HandleFunc("POST /api/v1/documents", CreateDocument(s, logger))
	mux.HandleFunc("GET /api/v1/documents/{id}", GetDocument(s, logger))
	mux.HandleFunc("PUT /api/v1/documents/{id}", UpdateDocument(s, logger))
	mux.HandleFunc("DELETE /api/v1/documents/{id}", DeleteDocument(s, logger))
	mux.HandleFunc("GET /api/v1/tags", ListTags(s, logger))
}
