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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/store/sqlite"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func testStore(t *testing.T) api.Store {
	t.Helper()
	s, err := sqlite.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

type spyCloser struct {
	mu      sync.Mutex
	calls   int
	err     error
	onClose func()
}

func (c *spyCloser) Close() error {
	c.mu.Lock()
	c.calls++
	onClose := c.onClose
	err := c.err
	c.mu.Unlock()

	if onClose != nil {
		onClose()
	}
	return err
}

func (c *spyCloser) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestHealthzEndpoint(t *testing.T) {
	t.Run("GET /healthz returns 200 OK JSON", func(t *testing.T) {
		mux := newMux(testStore(t), nil, testLogger())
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
		mux := newMux(testStore(t), nil, logger)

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
		mux := newMux(testStore(t), nil, testLogger())
		req := httptest.NewRequest(http.MethodPost, "/healthz", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
		}
	})
}

func TestNewMuxRegistersAPIRoutes(t *testing.T) {
	mux := newMux(testStore(t), nil, testLogger())

	for _, path := range []string{"/readyz", "/api/v1/tags"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want %d", path, rec.Code, http.StatusOK)
		}
	}
}

func TestNewMuxGitHubRoutes(t *testing.T) {
	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/github/login"},
		{http.MethodGet, "/api/v1/github/callback"},
		{http.MethodGet, "/api/v1/github/me"},
		{http.MethodDelete, "/api/v1/github/session"},
	}

	t.Run("non-nil GitHubAuth registers routes", func(t *testing.T) {
		mux := newMux(testStore(t), api.NewGitHubAuth("id", "secret", testLogger()), testLogger())
		for _, r := range routes {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
			if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
				t.Errorf("%s %s status = %d, want route registered", r.method, r.path, rec.Code)
			}
		}
	})

	t.Run("nil GitHubAuth leaves routes unregistered", func(t *testing.T) {
		mux := newMux(testStore(t), nil, testLogger())
		for _, r := range routes {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(r.method, r.path, nil))
			if rec.Code != http.StatusNotFound {
				t.Errorf("%s %s status = %d, want 404", r.method, r.path, rec.Code)
			}
		}
	})
}

func TestNewServerConfig(t *testing.T) {
	srv := newServer(testStore(t), nil, ":8080", testLogger())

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

func TestServeGracefulShutdownClosesStore(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen error: %v", err)
	}

	logger := testLogger()
	srv := newServer(testStore(t), nil, ln.Addr().String(), logger)
	closer := &spyCloser{}

	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		serveErr = serve(ctx, srv, ln, closer, shutdownTimeout, logger)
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

	if got := closer.count(); got != 1 {
		t.Fatalf("store.Close() called %d times, want 1", got)
	}
}

func TestServeGracefulShutdownOrdersDrainBeforeStoreClose(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen error: %v", err)
	}

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseSync sync.Once
	release := func() {
		releaseSync.Do(func() {
			close(releaseCh)
		})
	}

	var (
		eventsMu sync.Mutex
		events   []string
	)
	recordEvent := func(ev string) {
		eventsMu.Lock()
		events = append(events, ev)
		eventsMu.Unlock()
	}

	closer := &spyCloser{
		onClose: func() {
			recordEvent("store_closed")
		},
	}

	logger := testLogger()
	srv := newServer(testStore(t), nil, ln.Addr().String(), logger)
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(startedCh)
		<-releaseCh
		recordEvent("handler_completed")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "completed")
	})

	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		serveErr = serve(ctx, srv, ln, closer, shutdownTimeout, logger)
	}()

	client := &http.Client{Timeout: 5 * time.Second}
	type clientResult struct {
		status int
		body   string
		err    error
	}
	resCh := make(chan clientResult, 1)
	go func() {
		resp, reqErr := client.Get("http://" + ln.Addr().String() + "/slow")
		if reqErr != nil {
			resCh <- clientResult{err: reqErr}
			return
		}
		body, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		resCh <- clientResult{
			status: resp.StatusCode,
			body:   string(body),
			err:    errors.Join(readErr, closeErr),
		}
	}()

	t.Cleanup(func() {
		release()
		cancel()
		client.CloseIdleConnections()
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Errorf("background serve goroutine did not exit")
		}
	})

	select {
	case <-startedCh:
	case res := <-resCh:
		t.Fatalf("in-flight request ended before reaching handler: %+v", res)
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not receive request within timeout")
	}

	// Trigger shutdown while the request is in flight.
	cancel()

	// Ensure neither server exit nor store.Close() happens before the in-flight handler completes.
	select {
	case <-serveDone:
		t.Fatalf("serve() exited prematurely while request was in flight: %v", serveErr)
	case <-time.After(50 * time.Millisecond):
	}
	if got := closer.count(); got != 0 {
		t.Fatalf("store.Close() called %d times while request still in flight, want 0", got)
	}

	// Release in-flight handler and verify ordering: handler_completed -> store_closed.
	release()

	select {
	case res := <-resCh:
		client.CloseIdleConnections()
		if res.err != nil {
			t.Fatalf("in-flight request failed during shutdown: %v", res.err)
		}
		if res.status != http.StatusOK || res.body != "completed" {
			t.Fatalf("in-flight response = (%d, %q), want (200, %q)", res.status, res.body, "completed")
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

	eventsMu.Lock()
	gotEvents := slices.Clone(events)
	eventsMu.Unlock()

	wantEvents := []string{"handler_completed", "store_closed"}
	if !slices.Equal(gotEvents, wantEvents) {
		t.Fatalf("shutdown event order = %v, want %v", gotEvents, wantEvents)
	}
}

func TestServeForceClosesOnShutdownTimeoutAndClosesStore(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen error: %v", err)
	}

	startedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var releaseSync sync.Once
	release := func() {
		releaseSync.Do(func() {
			close(releaseCh)
		})
	}

	closer := &spyCloser{}
	logger := testLogger()
	srv := newServer(testStore(t), nil, ln.Addr().String(), logger)
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(startedCh)
		<-releaseCh
		w.WriteHeader(http.StatusOK)
	})

	ctx, cancel := context.WithCancel(context.Background())
	var serveErr error
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		serveErr = serve(ctx, srv, ln, closer, 30*time.Millisecond, logger)
	}()

	client := &http.Client{Timeout: 2 * time.Second}
	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		resp, reqErr := client.Get("http://" + ln.Addr().String() + "/hung")
		if reqErr == nil {
			_ = resp.Body.Close()
		}
	}()

	t.Cleanup(func() {
		release()
		cancel()
		client.CloseIdleConnections()
		<-reqDone
		select {
		case <-serveDone:
		case <-time.After(5 * time.Second):
			t.Errorf("background serve goroutine did not exit")
		}
	})

	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not receive request within timeout")
	}

	// Cancel context while handler remains blocked beyond 30ms drainTimeout.
	cancel()

	select {
	case <-serveDone:
	case <-time.After(5 * time.Second):
		t.Fatal("serve() did not force-close after drain timeout")
	}

	if !errors.Is(serveErr, context.DeadlineExceeded) {
		t.Fatalf("serve() error = %v, want errors.Is(_, context.DeadlineExceeded)", serveErr)
	}
	if got := closer.count(); got != 1 {
		t.Fatalf("store.Close() called %d times, want 1", got)
	}
}

type failingListener struct {
	err error
}

func (l failingListener) Accept() (net.Conn, error) { return nil, l.err }
func (l failingListener) Close() error              { return nil }
func (l failingListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0} }

func TestServePropagatesServeAndCloseErrors(t *testing.T) {
	serveSentinel := errors.New("accept failed")
	closeSentinel := errors.New("close failed")
	logger := testLogger()
	srv := newServer(testStore(t), nil, "127.0.0.1:0", logger)
	closer := &spyCloser{err: closeSentinel}

	err := serve(context.Background(), srv, failingListener{err: serveSentinel}, closer, shutdownTimeout, logger)
	if !errors.Is(err, serveSentinel) {
		t.Fatalf("serve() error = %v, want errors.Is(_, %v)", err, serveSentinel)
	}
	if !errors.Is(err, closeSentinel) {
		t.Fatalf("serve() error = %v, want errors.Is(_, %v)", err, closeSentinel)
	}
	if got := closer.count(); got != 1 {
		t.Fatalf("store.Close() called %d times, want 1", got)
	}
}

func TestRunFailsFastOnInvalidConfigStoreAndListen(t *testing.T) {
	t.Run("invalid PORT fails fast", func(t *testing.T) {
		lookup := func(key string) (string, bool) {
			if key == "PORT" {
				return "invalid", true
			}
			return "", false
		}
		err := run(context.Background(), lookup, testLogger())
		if err == nil || !strings.Contains(err.Error(), "PORT") {
			t.Fatalf("run() error = %v, want PORT validation error", err)
		}
	})

	t.Run("invalid DB_PATH fails fast", func(t *testing.T) {
		lookup := func(key string) (string, bool) {
			if key == "DB_PATH" {
				return "/tmp/data/", true
			}
			return "", false
		}
		err := run(context.Background(), lookup, testLogger())
		if err == nil || !strings.Contains(err.Error(), "DB_PATH") {
			t.Fatalf("run() error = %v, want DB_PATH validation error", err)
		}
	})

	t.Run("canceled context before sqlite open fails fast", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "postmortem.db")
		lookup := func(key string) (string, bool) {
			if key == "DB_PATH" {
				return dbPath, true
			}
			return "", false
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := run(ctx, lookup, testLogger())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run() error = %v, want errors.Is(_, context.Canceled)", err)
		}
	})

	t.Run("occupied port fails listen and closes opened store cleanly", func(t *testing.T) {
		var lc net.ListenConfig
		occupied, err := lc.Listen(context.Background(), "tcp", ":0")
		if err != nil {
			t.Fatalf("occupy port failed: %v", err)
		}
		t.Cleanup(func() { _ = occupied.Close() })

		port := occupied.Addr().(*net.TCPAddr).Port
		dbPath := filepath.Join(t.TempDir(), "postmortem.db")
		lookup := func(key string) (string, bool) {
			switch key {
			case "PORT":
				return strconv.Itoa(port), true
			case "DB_PATH":
				return dbPath, true
			default:
				return "", false
			}
		}

		err = run(context.Background(), lookup, testLogger())
		if err == nil || !strings.Contains(err.Error(), "listen on") {
			t.Fatalf("run() on occupied port error = %v, want listen error", err)
		}
	})
}
