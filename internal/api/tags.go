package api

import (
	"log/slog"
	"net/http"

	"github.com/PNU-IoT-Term/Backend/internal/domain"
)

// ListTags handles GET /api/v1/tags.
func ListTags(rd Reader, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tags, err := rd.ListTags(r.Context())
		if err != nil {
			writeError(w, logger, err)
			return
		}

		if tags == nil {
			tags = []domain.Tag{}
		}
		writeJSON(w, http.StatusOK, tags)
	}
}
