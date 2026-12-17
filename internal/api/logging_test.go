package api_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/PNU-IoT-Term/Backend/internal/api"
)

func TestLogRequests(t *testing.T) {
	tests := []struct {
		name, method, target string
		status               int
		wantLevel            string // empty: nothing logged
	}{
		{name: "success", method: http.MethodGet, target: "/api/v1/documents", status: 200, wantLevel: "INFO"},
		{name: "client error", method: http.MethodGet, target: "/api/v1/documents", status: 404, wantLevel: "WARN"},
		{name: "server error", method: http.MethodGet, target: "/api/v1/documents", status: 500, wantLevel: "ERROR"},
		{name: "query is not logged", method: http.MethodGet, target: "/api/v1/github/callback?code=oauth-secret", status: 302, wantLevel: "INFO"},
		{name: "liveness probe is quiet", method: http.MethodGet, target: "/healthz", status: 200},
		{name: "HEAD liveness probe is quiet", method: http.MethodHead, target: "/healthz", status: 200},
		{name: "readiness probe is quiet", method: http.MethodGet, target: "/readyz", status: 503},
		{name: "metrics scrape is quiet", method: http.MethodGet, target: "/metrics", status: 200},
		{name: "HEAD metrics scrape is quiet", method: http.MethodHead, target: "/metrics", status: 200},
		{name: "POST metrics is logged as WARN", method: http.MethodPost, target: "/metrics", status: 405, wantLevel: "WARN"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			h := api.LogRequests(slog.New(slog.NewJSONHandler(&buf, nil)),
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tc.status) }))

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.target, nil))

			if tc.wantLevel == "" {
				if buf.Len() != 0 {
					t.Fatalf("probe was logged: %s", buf.String())
				}
				return
			}
			if strings.Contains(buf.String(), "oauth-secret") {
				t.Fatalf("log leaks the query string: %s", buf.String())
			}
			var line map[string]any
			if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
				t.Fatalf("want exactly one JSON line, got %q: %v", buf.String(), err)
			}
			path, _, _ := strings.Cut(tc.target, "?")
			if line["level"] != tc.wantLevel || line["msg"] != "request completed" || line["method"] != tc.method ||
				line["path"] != path || line["status"] != float64(tc.status) {
				t.Errorf("unexpected log line: %v", line)
			}
			if _, ok := line["latency_ms"].(float64); !ok {
				t.Errorf("latency_ms missing: %v", line)
			}
			if id := rec.Header().Get("X-Request-Id"); id == "" || line["request_id"] != id {
				t.Errorf("request_id = %v, response header = %q, want the same non-empty id", line["request_id"], id)
			}
		})
	}
}

func TestLogRequestsRequestID(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	// A store failure must be traceable from the request line to its cause.
	h := api.LogRequests(logger, api.ListDocuments(&fakeReader{err: errors.New("disk full")}, logger))

	for _, tc := range []struct {
		sent string
		keep bool
	}{{"abc-123", true}, {"bad id\n", false}, {strings.Repeat("a", 65), false}} {
		buf.Reset()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/documents", nil)
		req.Header.Set("X-Request-Id", tc.sent)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		id := rec.Header().Get("X-Request-Id")
		if (id == tc.sent) != tc.keep {
			t.Errorf("sent id %q, got %q, want kept = %v", tc.sent, id, tc.keep)
		}
		if got := strings.Count(buf.String(), `"request_id":"`+id+`"`); got != 2 {
			t.Errorf("request_id appears in %d lines, want 2 (cause and request):\n%s", got, buf.String())
		}
	}
}
