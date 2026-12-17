package api

import (
	"log/slog"
	"net/http"
)

// Register mounts the readiness probe and the document and tag routes on mux.
// Document routes require a logged-in user; with a nil authH they always answer 401.
func Register(mux *http.ServeMux, s Store, authH *AuthHandler, logger *slog.Logger) {
	mux.HandleFunc("GET /readyz", Readyz(s))
	mux.Handle("GET /api/v1/documents", authH.RequireUser(ListDocuments(s, logger)))
	mux.Handle("POST /api/v1/documents", authH.RequireUser(CreateDocument(s, logger)))
	mux.Handle("GET /api/v1/documents/{id}", authH.RequireUser(GetDocument(s, logger)))
	mux.Handle("PUT /api/v1/documents/{id}", authH.RequireUser(UpdateDocument(s, logger)))
	mux.Handle("DELETE /api/v1/documents/{id}", authH.RequireUser(DeleteDocument(s, logger)))
	mux.HandleFunc("GET /api/v1/tags", ListTags(s, logger))
}
