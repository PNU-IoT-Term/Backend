package api

import (
	"context"
	"net/http"
	"time"
)

const readyzTimeout = 2 * time.Second

// Readyz reports 200 when the store answers Ping
// within readyzTimeout, 503 otherwise.
func Readyz(p Pinger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyzTimeout)
		defer cancel()

		err := p.Ping(ctx)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}
