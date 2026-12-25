// Package bootstrap wires the shared control-plane dependencies for Orbit
// binaries: PostgreSQL, Redis (degradable rate limiting), encryption key ring,
// JWT issuance, domain services and the runtime agent client.
package bootstrap

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"github.com/orbit-platform/orbit/internal/agent"
	"github.com/orbit-platform/orbit/internal/applications"
	"github.com/orbit-platform/orbit/internal/cleaner"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/deployments"
	"github.com/orbit-platform/orbit/internal/identity"
	"github.com/orbit-platform/orbit/internal/organizations"
	"github.com/orbit-platform/orbit/internal/platform/database"
	"github.com/orbit-platform/orbit/internal/platform/observability"
	"github.com/orbit-platform/orbit/internal/platform/redis"
	"github.com/orbit-platform/orbit/internal/platform/security"
	"github.com/orbit-platform/orbit/internal/projects"
	"github.com/orbit-platform/orbit/internal/secrets"
)

// Core is the shared control-plane dependency graph.
type Core struct {
	Cfg      *config.Config
	Logger   *slog.Logger
	Metrics  *observability.Metrics
	Pool     *pgxpool.Pool
	Redis    *goredis.Client
	Agent    *agent.Client
	Cipher   *security.Cipher
	Identity *identity.Service
	Orgs     *organizations.Service
	Projects *projects.Service
	Apps     *applications.Service
	Secrets  *secrets.Service
	Deploys  *deployments.Service
}

// Open opens PostgreSQL/Redis, constructs every domain service and creates the
// runtime agent client. Redis being down only degrades rate limiting (per
// ORBIT_RATE_LIMIT_FAIL_CLOSED); the API still starts.
func Open(ctx context.Context, cfg *config.Config, logger *slog.Logger, metrics *observability.Metrics) (*Core, error) {
	if logger == nil {
		logger = slog.Default()
	}
	pool, err := database.Open(ctx, cfg.DatabaseURL, database.PoolOptions{MaxConns: cfg.DBMaxConns, ConnectTimeout: cfg.DBConnectTO})
	if err != nil {
		return nil, err
	}
	c := &Core{Cfg: cfg, Logger: logger, Metrics: metrics, Pool: pool}
	if r, rerr := redis.Open(ctx, cfg.RedisURL); rerr != nil {
		logger.Warn("redis unavailable; distributed rate limiting degrades", "error", rerr.Error())
	} else {
		c.Redis = r
	}
	cipher, err := security.NewCipher(cfg.SecretActiveKey, cfg.SecretKeys)
	if err != nil {
		pool.Close()
		return nil, err
	}
	c.Cipher = cipher
	issuer, err := security.NewTokenIssuer(security.JWTIssuer, security.JWTAudience, cfg.JWTActiveKID, cfg.JWTKeys, cfg.JWTAccessTTL)
	if err != nil {
		pool.Close()
		return nil, err
	}
	idSvc, err := identity.NewService(pool, security.DefaultHasher(), issuer, cfg.RefreshTTL)
	if err != nil {
		pool.Close()
		return nil, err
	}
	c.Identity = idSvc
	c.Orgs = organizations.NewService(pool)
	c.Projects = projects.NewService(pool, c.Orgs, logger)
	c.Apps = applications.NewService(pool, c.Orgs, cipher, logger)
	c.Secrets = secrets.NewService(pool, c.Orgs, cipher, logger)
	c.Deploys = deployments.NewService(pool, c.Orgs, c.Apps, c.Secrets, cipher, logger)
	c.Deploys.SetMetrics(metrics)

	if cfg.AgentAddr != "" && cfg.AgentToken != "" {
		if ag, aerr := agent.DialClient(cfg, logger, metrics); aerr != nil {
			logger.Warn("runtime agent client unavailable; runtime operations will fail honestly", "error", aerr.Error())
		} else {
			c.Agent = ag
		}
	}
	var ca cleaner.Agent
	if c.Agent != nil {
		ca = c.Agent
	}
	cl := cleaner.New(pool, ca, logger)
	c.Apps.SetCleaner(cl)
	c.Projects.SetCleaner(cl)
	return c, nil
}

// Close releases connections.
func (c *Core) Close() {
	if c == nil {
		return
	}
	if c.Agent != nil {
		_ = c.Agent.Close()
	}
	if c.Redis != nil {
		_ = c.Redis.Close()
	}
	if c.Pool != nil {
		c.Pool.Close()
	}
}
