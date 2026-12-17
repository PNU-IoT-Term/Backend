// Helper functions for all API handlers
package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

// WriteJSON writes a JSON response with the given status code and value.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// Status is already sent; an encode error here means the client went away, nothing left to do.
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes an error response to the client
func writeError(w http.ResponseWriter, logger *slog.Logger, err error) {
	var mbe *http.MaxBytesError
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	case errors.Is(err, domain.ErrConflict):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "already exists"})
	case errors.As(err, &mbe):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
	case errors.Is(err, domain.ErrValidation):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	default:
		logger.Error("internal server error",
			slog.String("request_id", w.Header().Get(requestIDHeader)), // set by LogRequests
			slog.String("error", err.Error()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
	}
}
