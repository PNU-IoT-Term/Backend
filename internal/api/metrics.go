package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const metricsMaxRequestsInFlight = 16

// Metrics holds Prometheus collectors on a private registry for the backend server.
type Metrics struct {
	reg          *prometheus.Registry
	httpDuration *prometheus.HistogramVec
}

// NewMetrics registers the HTTP request duration histogram plus Go and process collectors.
// Metric and label names match log-api's PromQL contract (http_server_request_duration_seconds).
func NewMetrics() *Metrics {
	reg := prometheus.NewRegistry()
	httpDuration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "http_server_request_duration_seconds",
		Help:    "Duration of HTTP requests handled by backend.",
		Buckets: prometheus.DefBuckets,
	}, []string{"method", "route", "status"})

	reg.MustRegister(
		httpDuration,
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	return &Metrics{
		reg:          reg,
		httpDuration: httpDuration,
	}
}

// Handler serves the Prometheus text/OpenMetrics exposition endpoint (/metrics).
func (m *Metrics) Handler() http.Handler {
	if m == nil || m.reg == nil {
		return http.NotFoundHandler()
	}
	h := promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{
		MaxRequestsInFlight: metricsMaxRequestsInFlight,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// Middleware records HTTP request duration histograms by normalized method, matched ServeMux pattern,
// and status code. It must wrap the ServeMux so r.Pattern is populated after the handler runs.
func (m *Metrics) Middleware(next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	if m == nil || m.httpDuration == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isQuietRequest(r) {
			next.ServeHTTP(w, r)
			return
		}

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)
		elapsed := time.Since(start)

		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		m.httpDuration.WithLabelValues(
			normalizeMethodLabel(r.Method),
			route,
			strconv.Itoa(rec.status),
		).Observe(elapsed.Seconds())
	})
}

func isQuietRequest(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch r.URL.Path {
	case "/healthz", "/readyz", "/metrics":
		return true
	default:
		return false
	}
}

func normalizeMethodLabel(method string) string {
	switch method {
	case http.MethodGet,
		http.MethodHead,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}
