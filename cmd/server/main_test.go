package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func TestParsePort(t *testing.T) {
	tests := []struct {
		name    string
		envVal  string
		envSet  bool
		want    int
		wantErr bool
	}{
		{name: "unset uses default 8080", envSet: false, want: 8080},
		{name: "valid custom port", envSet: true, envVal: "9090", want: 9090},
		{name: "min port", envSet: true, envVal: "1", want: 1},
		{name: "max port", envSet: true, envVal: "65535", want: 65535},
		{name: "empty value fails", envSet: true, envVal: "", wantErr: true},
		{name: "non-numeric fails", envSet: true, envVal: "abc", wantErr: true},
		{name: "zero fails", envSet: true, envVal: "0", wantErr: true},
		{name: "negative fails", envSet: true, envVal: "-1", wantErr: true},
		{name: "above 65535 fails", envSet: true, envVal: "65536", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(key string) (string, bool) {
				if key != "PORT" {
					return "", false
				}
				return tc.envVal, tc.envSet
			}

			got, err := parsePort(lookup)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("parsePort() expected error, got port %d", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePort() unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("parsePort() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestHealthzEndpoint(t *testing.T) {
	t.Run("GET /healthz returns 200 OK JSON", func(t *testing.T) {
		mux := newMux(testLogger())
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
		}
		if body := rec.Body.String(); body != healthzResponse {
			t.Fatalf("body = %q, want %q", body, healthzResponse)
		}
	})

	t.Run("HEAD /healthz returns 200 OK with empty body and no warnings", func(t *testing.T) {
		var logBuf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
		mux := newMux(logger)

		req := httptest.NewRequest(http.MethodHead, "/healthz", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q, want %q", ct, "application/json")
		}
		if body := rec.Body.String(); body != "" {
			t.Fatalf("HEAD body = %q, want empty", body)
		}
		if logBuf.Len() != 0 {
			t.Fatalf("unexpected log output on HEAD /healthz: %s", logBuf.String())
		}
	})

	t.Run("POST /healthz returns 405 Method Not Allowed", func(t *testing.T) {
		mux := newMux(testLogger())
		req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
		}
	})
}

func TestNewServerConfig(t *testing.T) {
	srv := newServer(":8080", testLogger())

	if srv.Addr != ":8080" {
		t.Errorf("Addr = %q, want %q", srv.Addr, ":8080")
	}
	if srv.Handler == nil {
		t.Error("Handler must not be nil")
	}
	if srv.ErrorLog == nil {
		t.Error("ErrorLog must not be nil")
	}
	if srv.ReadHeaderTimeout != readHeaderTimeout {
		t.Errorf("ReadHeaderTimeout = %v, want %v", srv.ReadHeaderTimeout, readHeaderTimeout)
	}
	if srv.ReadTimeout != readTimeout {
		t.Errorf("ReadTimeout = %v, want %v", srv.ReadTimeout, readTimeout)
	}
	if srv.WriteTimeout != writeTimeout {
		t.Errorf("WriteTimeout = %v, want %v", srv.WriteTimeout, writeTimeout)
	}
	if srv.IdleTimeout != idleTimeout {
		t.Errorf("IdleTimeout = %v, want %v", srv.IdleTimeout, idleTimeout)
	}
}

func TestServeGracefulShutdown(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen error: %v", err)
	}

	logger := testLogger()
	srv := newServer(ln.Addr().String(), logger)

	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		serveErr = serve(ctx, srv, ln, logger)
	}()

	client := &http.Client{Timeout: 2 * time.Second}
	t.Cleanup(func() {
		cancel()
		client.CloseIdleConnections()
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Errorf("background serve goroutine did not exit")
		}
	})

	resp, err := client.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read response body failed: %v", readErr)
	}
	if closeErr != nil {
		t.Fatalf("close response body failed: %v", closeErr)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if string(body) != healthzResponse {
		t.Fatalf("body = %q, want %q", string(body), healthzResponse)
	}

	client.CloseIdleConnections()
	cancel()

	select {
	case <-serveDone:
		if serveErr != nil {
			t.Fatalf("serve() returned unexpected error: %v", serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve() did not shut down within timeout")
	}
}

func TestServeGracefulShutdownWaitsForInFlightRequest(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen error: %v", err)
	}

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	releaseOnce := func() {
		select {
		case <-releaseCh:
		default:
			close(releaseCh)
		}
	}

	logger := testLogger()
	srv := newServer(ln.Addr().String(), logger)
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(startedCh)
		<-releaseCh
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "completed")
	})

	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		serveErr = serve(ctx, srv, ln, logger)
	}()

	client := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(func() {
		releaseOnce()
		cancel()
		client.CloseIdleConnections()
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Errorf("background serve goroutine did not exit")
		}
	})

	respCh := make(chan *http.Response, 1)
	reqErrCh := make(chan error, 1)
	go func() {
		resp, reqErr := client.Get("http://" + ln.Addr().String() + "/slow")
		if reqErr != nil {
			reqErrCh <- reqErr
			return
		}
		respCh <- resp
	}()

	select {
	case <-startedCh:
	case err := <-reqErrCh:
		t.Fatalf("in-flight request failed before reaching handler: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not receive request within timeout")
	}

	// Trigger shutdown while the request is in flight.
	cancel()

	// Ensure server does not terminate before the in-flight handler completes.
	select {
	case <-serveDone:
		t.Fatalf("serve() exited prematurely while request was in flight: %v", serveErr)
	case <-time.After(50 * time.Millisecond):
	}

	// Release in-flight handler and verify both client response and clean shutdown succeed.
	releaseOnce()

	select {
	case err := <-reqErrCh:
		t.Fatalf("in-flight request failed during shutdown: %v", err)
	case resp := <-respCh:
		body, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		client.CloseIdleConnections()
		if readErr != nil {
			t.Fatalf("read in-flight body failed: %v", readErr)
		}
		if closeErr != nil {
			t.Fatalf("close in-flight body failed: %v", closeErr)
		}
		if resp.StatusCode != http.StatusOK || string(body) != "completed" {
			t.Fatalf("in-flight response = (%d, %q), want (200, %q)", resp.StatusCode, string(body), "completed")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight request did not complete within timeout")
	}

	select {
	case <-serveDone:
		if serveErr != nil {
			t.Fatalf("serve() returned unexpected error: %v", serveErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve() did not exit after in-flight request completed")
	}
}

type failingListener struct {
	err error
}

func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (l failingListener) Close() error              { return nil }
func (l failingListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0} }

func TestServePropagatesServeError(t *testing.T) {
	sentinel := errors.New("accept failed")
	logger := testLogger()
	srv := newServer("127.0.0.1:0", logger)

	err := serve(context.Background(), srv, failingListener{err: sentinel}, logger)
	if !errors.Is(err, sentinel) {
		t.Fatalf("serve() error = %v, want errors.Is(_, %v)", err, sentinel)
	}
}
