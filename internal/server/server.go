// Package server wires the Orbit HTTP API: authentication, domain routes,
// CORS, distributed rate limiting, structured request logging, recovery,
// security headers, metrics and graceful shutdown.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/orbit-platform/orbit/internal/agent"
	"github.com/orbit-platform/orbit/internal/applications"
	"github.com/orbit-platform/orbit/internal/cleaner"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/deployments"
	"github.com/orbit-platform/orbit/internal/identity"
	"github.com/orbit-platform/orbit/internal/organizations"
	"github.com/orbit-platform/orbit/internal/platform/admin"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/httpx"
	"github.com/orbit-platform/orbit/internal/platform/observability"
	"github.com/orbit-platform/orbit/internal/platform/redis"
	"github.com/orbit-platform/orbit/internal/platform/security"
	"github.com/orbit-platform/orbit/internal/projects"
	"github.com/orbit-platform/orbit/internal/runtime"
	"github.com/orbit-platform/orbit/internal/secrets"
)

// App is the assembled HTTP server.
type App struct {
	cfg     *config.Config
	logger  *slog.Logger
	metrics *observability.Metrics
	pool    *pgxpool.Pool
	rdb     *goredis.Client
	limiter *redis.Limiter
	router  http.Handler
}

// New builds all domain services and the router. pool must be open; rdb may
// be nil when Redis is unavailable (rate limiting is then a no-op).
func New(ctx context.Context, cfg *config.Config, pool *pgxpool.Pool, rdb *goredis.Client, logger *slog.Logger, metrics *observability.Metrics, ag *agent.Client) (*App, error) {
	if logger == nil {
		logger = slog.Default()
	}
	hasher := security.DefaultHasher()
	issuer, err := security.NewTokenIssuer(security.JWTIssuer, security.JWTAudience, cfg.JWTActiveKID, cfg.JWTKeys, cfg.JWTAccessTTL)
	if err != nil {
		return nil, err
	}
	identitySvc, err := identity.NewService(pool, hasher, issuer, cfg.RefreshTTL)
	if err != nil {
		return nil, err
	}
	cipher, err := security.NewCipher(cfg.SecretActiveKey, cfg.SecretKeys)
	if err != nil {
		return nil, err
	}
	orgs := organizations.NewService(pool)
	projectsSvc := projects.NewService(pool, orgs, logger)
	secretsSvc := secrets.NewService(pool, orgs, cipher, logger)
	appsSvc := applications.NewService(pool, orgs, cipher, logger)
	depsSvc := deployments.NewService(pool, orgs, appsSvc, secretsSvc, cipher, logger)
	depsSvc.SetMetrics(metrics)

	var runtimeAgent runtime.Agent
	var cleanupAgent cleaner.Agent
	if ag != nil {
		runtimeAgent = ag
		cleanupAgent = ag
	}
	cl := cleaner.New(pool, cleanupAgent, logger)
	appsSvc.SetCleaner(cl)
	projectsSvc.SetCleaner(cl)

	app := &App{cfg: cfg, logger: logger, metrics: metrics, pool: pool, rdb: rdb,
		limiter: redis.NewLimiter(rdb, cfg.RateLimitFailClosed, logger, metrics)}

	idH := identity.NewHandler(identitySvc, logger, cfg.CookieSecure)
	orgH := organizations.NewHandler(orgs, logger)
	projH := projects.NewHandler(projectsSvc, logger)
	appH := applications.NewHandler(appsSvc, logger)
	secH := secrets.NewHandler(secretsSvc, logger)
	depH := deployments.NewHandler(depsSvc, orgs, logger)
	rtH := runtime.NewHandler(cfg, pool, orgs, depsSvc, runtimeAgent, logger)

	r := chi.NewRouter()
	r.Use(httpx.RequestID)
	r.Use(app.cors)
	r.Use(httpx.SecurityHeaders(cfg.CookieSecure || cfg.IsProduction()))
	r.Use(httpx.RequestLogger(logger))
	r.Use(httpx.Recoverer)
	r.Use(httpx.Metrics(metrics))
	r.Use(httpx.MaxBytes(2 << 20))

	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]any{"status": "ok", "service": "orbit-api"})
	})
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		c, cancel := context.WithTimeout(req.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(c); err != nil {
			httpx.Error(w, req, apperr.Unavailable("NOT_READY", "database is not reachable"))
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{"status": "ready", "database": "ok"})
	})

	r.Route("/api/v1", func(api chi.Router) {
		api.Use(app.rateLimit)
		api.Route("/auth", func(auth chi.Router) {
			idH.Mount(auth)
		})
		api.Group(func(p chi.Router) {
			p.Use(identitySvc.RequireAuth)
			orgH.Mount(p)
			projH.Mount(p)
			appH.Mount(p)
			secH.Mount(p)
			depH.Mount(p)
			depH.MountStream(p)
			rtH.Mount(p)
		})
	})
	app.router = r
	return app, nil
}

// Handler returns the root HTTP handler.
func (a *App) Handler() http.Handler { return a.router }

func itoa(n int) string { return strconv.Itoa(n) }

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *App) rateCategory(r *http.Request) (string, int) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/v1/auth/") {
		return "auth", a.cfg.AuthRateLimitPerMinute
	}
	if r.Method == http.MethodPost && (strings.HasSuffix(p, "/deployments") || strings.HasSuffix(p, "/rollback")) {
		return "deployments", a.cfg.DeploymentRatePerMin
	}
	return "api", a.cfg.RateLimitPerMinute
}

func (a *App) rateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.limiter == nil {
			next.ServeHTTP(w, r)
			return
		}
		category, limit := a.rateCategory(r)
		if limit <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		subject := clientIP(r)
		dec, err := a.limiter.Allow(r.Context(), category, subject, limit, time.Minute)
		if err != nil {
			if a.cfg.RateLimitFailClosed {
				httpx.Error(w, r, apperr.Unavailable("RATE_LIMIT_UNAVAILABLE", "rate limiter is temporarily unavailable"))
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if !dec.Allowed {
			if a.metrics != nil {
				a.metrics.RateLimitRejected.WithLabelValues(category).Inc()
			}
			secs := int(dec.RetryAfter.Seconds())
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", itoa(secs))
			httpx.Error(w, r, apperr.TooMany("rate limit exceeded; retry later"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && strings.TrimSpace(a.cfg.ConsoleOrigin) == origin {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-Request-ID, X-Orbit-CSRF")
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			w.Header().Set("Allow", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Run serves the public API and the private admin/health listener until ctx is
// cancelled and then drains within the configured shutdown window.
func (a *App) Run(ctx context.Context) error {
	srv := &http.Server{Addr: a.cfg.HTTPAddr, Handler: a.router, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	errCh := make(chan error, 3)
	go func() {
		a.logger.Info("orbit-api listening", "addr", a.cfg.HTTPAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	if a.cfg.MetricsAddr != "" {
		go func() {
			if err := admin.Serve(ctx, admin.Options{Addr: a.cfg.MetricsAddr, Token: a.cfg.MetricsToken, Metrics: a.metrics,
				Ready: func(c context.Context) error { return a.pool.Ping(c) }}); err != nil {
				errCh <- err
			}
		}()
	}
	select {
	case <-ctx.Done():
	case err := <-errCh:
		return err
	}
	drain, cancel := context.WithTimeout(context.Background(), a.cfg.ShutdownWindow)
	defer cancel()
	if err := srv.Shutdown(drain); err != nil {
		return err
	}
	_ = a.metrics
	return nil
}

var _ = uuid.Nil
