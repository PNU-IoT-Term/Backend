package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/PNU-IoT-Term/Backend/internal/api"
)

func TestMetricsMiddlewareRecordsHistogram(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		target     string
		wantMethod string
		wantRoute  string
		wantStatus string
	}{
		{
			name:       "matched route with path param returns 200",
			method:     http.MethodGet,
			target:     "/api/v1/documents/42",
			wantMethod: "GET",
			wantRoute:  "GET /api/v1/documents/{id}",
			wantStatus: "200",
		},
		{
			name:       "implicit 200 status without explicit WriteHeader",
			method:     http.MethodGet,
			target:     "/api/v1/tags",
			wantMethod: "GET",
			wantRoute:  "GET /api/v1/tags",
			wantStatus: "200",
		},
		{
			name:       "Write before WriteHeader preserves implicit 200",
			method:     http.MethodGet,
			target:     "/api/v1/write-then-header",
			wantMethod: "GET",
			wantRoute:  "GET /api/v1/write-then-header",
			wantStatus: "200",
		},
		{
			name:       "client error 400",
			method:     http.MethodPost,
			target:     "/api/v1/documents",
			wantMethod: "POST",
			wantRoute:  "POST /api/v1/documents",
			wantStatus: "400",
		},
		{
			name:       "method not allowed 405 records unmatched route",
			method:     http.MethodDelete,
			target:     "/api/v1/tags",
			wantMethod: "DELETE",
			wantRoute:  "unmatched",
			wantStatus: "405",
		},
		{
			name:       "POST metrics is not quiet and records 405",
			method:     http.MethodPost,
			target:     "/metrics",
			wantMethod: "POST",
			wantRoute:  "unmatched",
			wantStatus: "405",
		},
		{
			name:       "server error 500 matches PromQL 5xx status label",
			method:     http.MethodGet,
			target:     "/api/v1/documents",
			wantMethod: "GET",
			wantRoute:  "GET /api/v1/documents",
			wantStatus: "500",
		},
		{
			name:       "duplicate WriteHeader records first status only",
			method:     http.MethodPut,
			target:     "/api/v1/documents/9",
			wantMethod: "PUT",
			wantRoute:  "PUT /api/v1/documents/{id}",
			wantStatus: "201",
		},
		{
			name:       "unmatched route collapses cardinality to unmatched",
			method:     http.MethodGet,
			target:     "/api/v1/nonexistent/random-path-123",
			wantMethod: "GET",
			wantRoute:  "unmatched",
			wantStatus: "404",
		},
		{
			name:       "HEAD request keeps HEAD method label",
			method:     http.MethodHead,
			target:     "/api/v1/tags",
			wantMethod: "HEAD",
			wantRoute:  "GET /api/v1/tags",
			wantStatus: "200",
		},
		{
			name:       "non-standard HTTP method normalizes to OTHER",
			method:     "PROPFIND",
			target:     "/api/v1/nonexistent",
			wantMethod: "OTHER",
			wantRoute:  "unmatched",
			wantStatus: "404",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := api.NewMetrics()
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/documents/{id}", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})
			mux.HandleFunc("GET /api/v1/tags", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("[]"))
			})
			mux.HandleFunc("GET /api/v1/write-then-header", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("ok"))
				w.WriteHeader(http.StatusInternalServerError)
			})
			mux.HandleFunc("POST /api/v1/documents", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
			})
			mux.HandleFunc("GET /api/v1/documents", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			})
			mux.HandleFunc("PUT /api/v1/documents/{id}", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				w.WriteHeader(http.StatusInternalServerError)
			})
			mux.Handle("GET /metrics", m.Handler())

			h := m.Middleware(mux)
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.target, nil))

			body := scrapeMetrics(t, h)
			wantCount := fmt.Sprintf(
				`http_server_request_duration_seconds_count{method=%q,route=%q,status=%q} 1`,
				tc.wantMethod, tc.wantRoute, tc.wantStatus,
			)
			if !hasMetricLine(body, wantCount) {
				t.Fatalf("metrics missing exact line %q:\n%s", wantCount, grepLines(body, "http_server_request_duration_seconds"))
			}

			wantInfBucket := fmt.Sprintf(
				`http_server_request_duration_seconds_bucket{method=%q,route=%q,status=%q,le="+Inf"} 1`,
				tc.wantMethod, tc.wantRoute, tc.wantStatus,
			)
			if !hasMetricLine(body, wantInfBucket) {
				t.Fatalf("metrics missing exact +Inf bucket %q:\n%s", wantInfBucket, grepLines(body, "http_server_request_duration_seconds"))
			}

			if strings.Contains(body, "random-path-123") || strings.Contains(body, "PROPFIND") {
				t.Fatalf("metrics leaked high-cardinality path or non-standard method:\n%s", grepLines(body, "http_server_request_duration_seconds"))
			}
		})
	}
}

func TestMetricsMiddlewareSkipsQuietPaths(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		status int
	}{
		{name: "GET liveness probe", method: http.MethodGet, path: "/healthz", status: http.StatusOK},
		{name: "HEAD liveness probe", method: http.MethodHead, path: "/healthz", status: http.StatusOK},
		{name: "GET readiness probe", method: http.MethodGet, path: "/readyz", status: http.StatusServiceUnavailable},
		{name: "HEAD readiness probe", method: http.MethodHead, path: "/readyz", status: http.StatusServiceUnavailable},
		{name: "GET metrics scrape", method: http.MethodGet, path: "/metrics", status: http.StatusOK},
		{name: "HEAD metrics scrape", method: http.MethodHead, path: "/metrics", status: http.StatusOK},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := api.NewMetrics()
			mux := http.NewServeMux()
			mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			})
			mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
			})
			mux.Handle("GET /metrics", m.Handler())

			h := m.Middleware(mux)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if rec.Code != tc.status {
				t.Fatalf("%s %s status = %d, want %d", tc.method, tc.path, rec.Code, tc.status)
			}
			if tc.method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("%s %s body length = %d, want 0", tc.method, tc.path, rec.Body.Len())
			}
			if tc.method == http.MethodHead && tc.path == "/metrics" {
				if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
					t.Fatalf("HEAD /metrics Content-Type = %q, want text/plain*", ct)
				}
			}

			body := scrapeMetrics(t, h)
			if strings.Contains(body, "http_server_request_duration_seconds_count{") {
				t.Fatalf("quiet request %s %s must not be recorded in HTTP histogram:\n%s", tc.method, tc.path, grepLines(body, "http_server_request_duration_seconds"))
			}
		})
	}
}

func TestMetricsHandlerExposesRuntimeAndDefBuckets(t *testing.T) {
	m := api.NewMetrics()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/tags", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /metrics", m.Handler())

	h := m.Middleware(mux)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("Content-Type = %q, want text/plain*", ct)
	}

	body := rec.Body.String()
	wantCount := `http_server_request_duration_seconds_count{method="GET",route="GET /api/v1/tags",status="200"} 2`
	if !hasMetricLine(body, wantCount) {
		t.Fatalf("metrics missing exact accumulated count %q:\n%s", wantCount, grepLines(body, "http_server_request_duration_seconds"))
	}
	for _, le := range []string{"0.005", "0.01", "0.025", "0.05", "0.1", "0.25", "0.5", "1", "2.5", "5", "10", "+Inf"} {
		wantPrefix := fmt.Sprintf(
			`http_server_request_duration_seconds_bucket{method="GET",route="GET /api/v1/tags",status="200",le=%q} `,
			le,
		)
		if !hasMetricLineWithPrefix(body, wantPrefix) {
			t.Errorf("metrics missing bucket line starting with %q", wantPrefix)
		}
	}
	if !hasMetricLineWithPrefix(body, "go_goroutines ") {
		t.Error("metrics missing Go runtime collector (go_goroutines)")
	}
	if !hasMetricLineWithPrefix(body, "process_resident_memory_bytes ") {
		t.Error("metrics missing process collector (process_resident_memory_bytes)")
	}
}

func TestMetricsNilZeroValueAndNilNextSafety(t *testing.T) {
	t.Run("nil receiver Middleware passes through", func(t *testing.T) {
		var m *api.Metrics
		called := false
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		})

		rec := httptest.NewRecorder()
		m.Middleware(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil))
		if !called || rec.Code != http.StatusNoContent {
			t.Fatalf("nil Metrics.Middleware: called=%v status=%d, want true / 204", called, rec.Code)
		}
	})

	t.Run("nil receiver Handler returns 404 without panic", func(t *testing.T) {
		var m *api.Metrics
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("nil Metrics.Handler status = %d, want 404", rec.Code)
		}
	})

	t.Run("zero-value Metrics is safe for Middleware and Handler", func(t *testing.T) {
		m := &api.Metrics{}
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("zero-value Metrics.Handler status = %d, want 404", rec.Code)
		}

		called := false
		next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusCreated)
		})
		rec = httptest.NewRecorder()
		m.Middleware(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil))
		if !called || rec.Code != http.StatusCreated {
			t.Fatalf("zero-value Metrics.Middleware: called=%v status=%d, want true / 201", called, rec.Code)
		}
	})

	t.Run("nil next handler defaults to 404 without panic", func(t *testing.T) {
		m := api.NewMetrics()
		rec := httptest.NewRecorder()
		m.Middleware(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("Metrics.Middleware(nil) status = %d, want 404", rec.Code)
		}

		var nilM *api.Metrics
		rec = httptest.NewRecorder()
		nilM.Middleware(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("nil Metrics.Middleware(nil) status = %d, want 404", rec.Code)
		}
	})
}

func TestMetricsMiddlewareStackedWithLogRequestsAndResponseController(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	m := api.NewMetrics()

	var flushErr error
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/documents/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
		flushErr = http.NewResponseController(w).Flush()
	})
	mux.Handle("GET /metrics", m.Handler())

	h := api.LogRequests(logger, m.Middleware(mux))

	// Normal request: logged, measured with matched route, ResponseController.Flush succeeds.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/documents/7", nil)
	req.Header.Set("X-Request-Id", "req-stacked-1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if flushErr != nil {
		t.Fatalf("ResponseController.Flush() error = %v, want nil (Unwrap chain broken)", flushErr)
	}
	if !rec.Flushed {
		t.Error("expected underlying ResponseRecorder to be flushed")
	}
	if got := rec.Header().Get("X-Request-Id"); got != "req-stacked-1" {
		t.Errorf("X-Request-Id = %q, want req-stacked-1", got)
	}

	// Scrape /metrics through full stack: neither logged nor counted.
	body := scrapeMetrics(t, h)
	wantCount := `http_server_request_duration_seconds_count{method="GET",route="GET /api/v1/documents/{id}",status="200"} 1`
	if !hasMetricLine(body, wantCount) {
		t.Fatalf("metrics missing %q:\n%s", wantCount, grepLines(body, "http_server_request_duration_seconds"))
	}

	var line map[string]any
	if err := json.Unmarshal(logBuf.Bytes(), &line); err != nil {
		t.Fatalf("want exactly one JSON log line (excluding /metrics), got %q: %v", logBuf.String(), err)
	}
	if line["request_id"] != "req-stacked-1" || line["path"] != "/api/v1/documents/7" || line["status"] != float64(http.StatusOK) {
		t.Errorf("unexpected stacked log line: %v", line)
	}
}

func TestMetricsMiddlewareConcurrentRequests(t *testing.T) {
	m := api.NewMetrics()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/tags", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET /metrics", m.Handler())

	h := m.Middleware(mux)

	const workers = 8
	const perWorker = 10
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range perWorker {
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/tags", nil))
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/metrics", nil))
			}
		}()
	}
	wg.Wait()

	body := scrapeMetrics(t, h)
	wantCount := fmt.Sprintf(
		`http_server_request_duration_seconds_count{method="GET",route="GET /api/v1/tags",status="200"} %d`,
		workers*perWorker,
	)
	if !hasMetricLine(body, wantCount) {
		t.Fatalf("concurrent count mismatch, want exact line %q:\n%s", wantCount, grepLines(body, "http_server_request_duration_seconds"))
	}
}

func scrapeMetrics(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
	}
	return rec.Body.String()
}

func hasMetricLine(body, wantLine string) bool {
	return slices.Contains(strings.Split(body, "\n"), wantLine)
}

func hasMetricLineWithPrefix(body, prefix string) bool {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func grepLines(s, sub string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, sub) {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}
