package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/PNU-IoT-Term/Backend/internal/api"
	"github.com/PNU-IoT-Term/Backend/internal/auth"
	"github.com/PNU-IoT-Term/Backend/internal/config"
	"github.com/PNU-IoT-Term/Backend/internal/store/sqlite"
)

const (
	dbOpenTimeout     = 5 * time.Second
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 10 * time.Second
	idleTimeout       = 60 * time.Second
	shutdownTimeout   = 10 * time.Second
	healthzResponse   = `{"status":"ok"}`
	defaultAdminName  = "관리자"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.LookupEnv, logger); err != nil {
		logger.Error("server exited with error", slog.String("error", err.Error()))
		os.Exit(1)
	}
}

func run(ctx context.Context, lookupEnv func(string) (string, bool), logger *slog.Logger) error {
	cfg, err := config.Load(lookupEnv)
	if err != nil {
		return err
	}

	jwtCodec, err := auth.NewHS256([]byte(cfg.JWTSecret), auth.DefaultTokenTTL)
	if err != nil {
		return fmt.Errorf("init jwt signer: %w", err)
	}
	hasher, err := auth.NewPasswordHasher(auth.DefaultPBKDF2Iterations)
	if err != nil {
		return fmt.Errorf("init password hasher: %w", err)
	}

	openCtx, openCancel := context.WithTimeout(ctx, dbOpenTimeout)
	store, err := sqlite.Open(openCtx, cfg.DBPath)
	openCancel()
	if err != nil {
		return err
	}

	if cfg.AdminEmail != "" {
		seedCtx, seedCancel := context.WithTimeout(ctx, dbOpenTimeout)
		seedErr := seedAdmin(seedCtx, store, hasher, cfg.AdminEmail, cfg.AdminPassword, logger)
		seedCancel()
		if seedErr != nil {
			return errors.Join(seedErr, closeStore(store, logger))
		}
	}

	addr := fmt.Sprintf(":%d", cfg.Port)
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return errors.Join(fmt.Errorf("listen on %s: %w", addr, err), closeStore(store, logger))
	}

	authH := api.NewAuthHandler(store, jwtCodec, hasher, logger)

	var gh *api.GitHubAuth
	var ghSessions api.GitHubSessionResolver
	if cfg.GitHubClientID != "" {
		gh = api.NewGitHubAuth(cfg.GitHubClientID, cfg.GitHubClientSecret, authH, logger)
		ghSessions = gh
	} else {
		logger.Warn("GITHUB_CLIENT_ID not set, github login and account linking disabled")
	}

	repoH := api.NewRepoHandler(store, ghSessions, logger)
	srv := newServer(store, authH, gh, repoH, addr, logger)
	return serve(ctx, srv, ln, store, shutdownTimeout, logger)
}

func seedAdmin(
	ctx context.Context,
	store *sqlite.Store,
	hasher *auth.PasswordHasher,
	email string,
	password string,
	logger *slog.Logger,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("seed initial admin user: %w", err)
	}
	pwHash, err := hasher.Hash(password)
	if err != nil {
		return fmt.Errorf("hash initial admin password: %w", err)
	}
	created, err := store.EnsureAdminUser(ctx, email, defaultAdminName, pwHash)
	if err != nil {
		return fmt.Errorf("seed initial admin user: %w", err)
	}
	if created {
		logger.Info("initial admin user seeded", slog.String("email", email))
	} else {
		logger.Info("initial admin user already exists, skipping seed", slog.String("email", email))
	}
	return nil
}

// newMux builds the router; authH, gh, repoH, and metrics may be nil to leave their routes unregistered.
// Without authH the document routes stay registered but reject every request.
func newMux(
	s api.Store,
	authH *api.AuthHandler,
	gh *api.GitHubAuth,
	repoH *api.RepoHandler,
	metrics *api.Metrics,
	logger *slog.Logger,
) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		if _, err := io.WriteString(w, healthzResponse); err != nil {
			logger.Warn("failed to write healthz response", slog.String("error", err.Error()))
		}
	})

	api.Register(mux, s, authH, logger)
	if authH != nil {
		authH.Register(mux)
	}
	if gh != nil {
		gh.Register(mux)
	}
	if repoH != nil {
		repoH.Register(mux)
	}
	if metrics != nil {
		mux.Handle("GET /metrics", metrics.Handler())
	}
	return mux
}

func newServer(
	s api.Store,
	authH *api.AuthHandler,
	gh *api.GitHubAuth,
	repoH *api.RepoHandler,
	addr string,
	logger *slog.Logger,
) *http.Server {
	metrics := api.NewMetrics()
	mux := newMux(s, authH, gh, repoH, metrics, logger)
	return &http.Server{
		Addr:              addr,
		Handler:           api.LogRequests(logger, metrics.Middleware(mux)),
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}
}

func serve(
	ctx context.Context,
	srv *http.Server,
	ln net.Listener,
	store io.Closer,
	drainTimeout time.Duration,
	logger *slog.Logger,
) error {
	errCh := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	logger.Info("server listening", slog.String("addr", ln.Addr().String()))

	var runErr error
	select {
	case serveErr := <-errCh:
		// Even on listener failure, drain any already-accepted in-flight handlers before closing store.
		drainErr := shutdownServer(srv, drainTimeout)
		runErr = errors.Join(serveErr, drainErr)
	case <-ctx.Done():
		logger.Info("shutdown signal received, draining connections")
		drainErr := shutdownServer(srv, drainTimeout)
		serveErr := <-errCh
		runErr = errors.Join(drainErr, serveErr)
	}

	// Always close the store strictly after HTTP serving and in-flight request draining finish.
	closeErr := closeStore(store, logger)
	finalErr := errors.Join(runErr, closeErr)
	if finalErr != nil {
		return finalErr
	}

	logger.Info("server stopped cleanly")
	return nil
}

func shutdownServer(srv *http.Server, timeout time.Duration) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	shutdownErr := srv.Shutdown(shutdownCtx)
	if shutdownErr == nil {
		return nil
	}

	forceCloseErr := srv.Close()
	return errors.Join(fmt.Errorf("graceful shutdown failed: %w", shutdownErr), forceCloseErr)
}

func closeStore(store io.Closer, logger *slog.Logger) error {
	if store == nil {
		return nil
	}
	if err := store.Close(); err != nil {
		logger.Error("failed to close store", slog.String("error", err.Error()))
		return fmt.Errorf("close store: %w", err)
	}
	return nil
}
