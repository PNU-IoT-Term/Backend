package api_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/PNU-IoT-Term/Backend/internal/api"
)

// fakePinger satisfies api.Pinger without a real database.
type fakePinger struct {
	err         error
	called      bool
	hadDeadline bool
}

func (f *fakePinger) Ping(ctx context.Context) error {
	f.called = true
	_, f.hadDeadline = ctx.Deadline()
	return f.err
}

func TestReadyz(t *testing.T) {
	tests := []struct {
		name     string
		pingErr  error
		wantCode int
	}{
		{name: "store reachable returns 200", pingErr: nil, wantCode: http.StatusOK},
		{name: "store unreachable returns 503", pingErr: errors.New("db down"), wantCode: http.StatusServiceUnavailable},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePinger{err: tc.pingErr}
			req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
			rec := httptest.NewRecorder()

			api.Readyz(p).ServeHTTP(rec, req)

			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantCode)
			}
			if !p.called {
				t.Fatal("Ping was not called")
			}
			if !p.hadDeadline {
				t.Fatal("Ping called without a deadline; wrap r.Context() with context.WithTimeout")
			}
		})
	}
}
