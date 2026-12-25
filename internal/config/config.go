// Package config loads Orbit configuration from the environment. Every
// component reads the same Config type; unused fields are ignored by each
// binary. Sensible development defaults are applied, while production requires
// explicit secrets.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/orbit-platform/orbit/internal/platform/security"
)

// Config is the fully resolved runtime configuration.
type Config struct {
	Service     string
	Environment string
	LogLevel    string

	HTTPAddr      string
	MetricsAddr   string
	MetricsToken  string
	ConsoleOrigin string

	DatabaseURL    string
	DBMaxConns     int32
	DBConnectTO    time.Duration
	DBQueryTO      time.Duration
	ShutdownWindow time.Duration

	RedisURL string

	NATSURL        string
	NATSStream     string
	NATSDLQSubject string

	JWTAccessTTL    time.Duration
	RefreshTTL      time.Duration
	JWTKeys         map[string][]byte
	JWTActiveKID    string
	SecretKeys      map[int][]byte
	SecretActiveKey int
	CookieSecure    bool

	AgentAddr       string
	AgentListenAddr string
	AgentToken      string
	AgentTLSCert    string
	AgentTLSKey     string
	AgentTLSCA      string
	KubeConfig      string
	BaseDomain      string
	IngressClass    string
	NamespacePrefix string

	WorkerConcurrency int
	OutboxBatchSize   int
	OutboxPollEvery   time.Duration
	ReconcilerEvery   time.Duration
	WorkerMaxDeliver  int
	WorkerAckWait     time.Duration
	FetchTimeout      time.Duration
	BuildTimeout      time.Duration
	ReadinessTimeout  time.Duration
	ReadinessPoll     time.Duration
	StaleAfter        time.Duration
	WorkspaceDir      string
	DockerBinary      string
	GitBinary         string
	RegistryURL       string
	RegistryInsecure  bool
	ImagePrefix       string

	S3Endpoint     string
	S3Region       string
	S3Bucket       string
	S3AccessKey    string
	S3SecretKey    string
	S3UsePathStyle bool
	S3Prefix       string

	RateLimitPerMinute     int
	AuthRateLimitPerMinute int
	DeploymentRatePerMin   int
	RateLimitFailClosed    bool

	// Warnings are non-fatal notes (for example development key fallbacks) to
	// log once at startup.
	Warnings []string
}

const (
	DefaultNATSStream = "ORBIT_EVENTS"
	DefaultBaseDomain = "orbit.local"
)

// Load builds Config for the named service from environment variables. It
// returns an error for malformed values and for missing production secrets.
func Load(service string) (*Config, error) {
	env := newEnvParser()
	c := &Config{Service: service}

	c.Environment = strings.ToLower(env.str("ORBIT_ENV", "development"))
	c.LogLevel = env.str("ORBIT_LOG_LEVEL", "info")
	c.HTTPAddr = env.str("ORBIT_HTTP_ADDR", ":8080")
	c.MetricsAddr = env.str("ORBIT_METRICS_ADDR", "127.0.0.1:9090")
	c.MetricsToken = os.Getenv("ORBIT_METRICS_TOKEN")
	c.ConsoleOrigin = env.str("ORBIT_CONSOLE_ORIGIN", "http://localhost:5173")

	prod := c.Environment == "production"
	c.DatabaseURL = env.str("ORBIT_DATABASE_URL", "postgres://orbit:orbit@127.0.0.1:5432/orbit?sslmode=disable")
	c.DBMaxConns = int32(env.integer("ORBIT_DB_MAX_CONNS", 10))
	c.DBConnectTO = env.duration("ORBIT_DB_CONNECT_TIMEOUT", 15*time.Second)
	c.DBQueryTO = env.duration("ORBIT_DB_QUERY_TIMEOUT", 5*time.Second)
	c.ShutdownWindow = env.duration("ORBIT_SHUTDOWN_TIMEOUT", 20*time.Second)
	c.RedisURL = env.str("ORBIT_REDIS_URL", "redis://127.0.0.1:6379/0")
	c.NATSURL = env.str("ORBIT_NATS_URL", "nats://127.0.0.1:4222")
	c.NATSStream = env.str("ORBIT_NATS_STREAM", DefaultNATSStream)
	c.NATSDLQSubject = env.str("ORBIT_NATS_DLQ_SUBJECT", "orbit.dlq")

	c.JWTAccessTTL = env.duration("ORBIT_JWT_ACCESS_TTL", 15*time.Minute)
	c.RefreshTTL = env.duration("ORBIT_REFRESH_TTL", 30*24*time.Hour)
	c.CookieSecure = env.boolean("ORBIT_COOKIE_SECURE", prod)

	c.AgentAddr = env.str("ORBIT_AGENT_ADDR", "127.0.0.1:9443")
	c.AgentListenAddr = env.str("ORBIT_AGENT_LISTEN_ADDR", ":9443")
	c.AgentToken = os.Getenv("ORBIT_AGENT_TOKEN")
	c.AgentTLSCert = os.Getenv("ORBIT_AGENT_TLS_CERT")
	c.AgentTLSKey = os.Getenv("ORBIT_AGENT_TLS_KEY")
	c.AgentTLSCA = os.Getenv("ORBIT_AGENT_TLS_CA")
	c.KubeConfig = os.Getenv("ORBIT_KUBECONFIG")
	c.BaseDomain = env.str("ORBIT_BASE_DOMAIN", DefaultBaseDomain)
	c.IngressClass = env.str("ORBIT_INGRESS_CLASS", "nginx")
	c.NamespacePrefix = env.str("ORBIT_NAMESPACE_PREFIX", "orbit")

	c.WorkerConcurrency = env.integer("ORBIT_WORKER_CONCURRENCY", 4)
	c.OutboxBatchSize = env.integer("ORBIT_OUTBOX_BATCH_SIZE", 100)
	c.OutboxPollEvery = env.duration("ORBIT_OUTBOX_POLL_INTERVAL", 500*time.Millisecond)
	c.ReconcilerEvery = env.duration("ORBIT_RECONCILER_INTERVAL", 10*time.Second)
	c.WorkerMaxDeliver = env.integer("ORBIT_WORKER_MAX_DELIVER", 5)
	c.WorkerAckWait = env.duration("ORBIT_WORKER_ACK_WAIT", 2*time.Minute)
	c.FetchTimeout = env.duration("ORBIT_FETCH_TIMEOUT", 3*time.Minute)
	c.BuildTimeout = env.duration("ORBIT_BUILD_TIMEOUT", 20*time.Minute)
	c.ReadinessTimeout = env.duration("ORBIT_READINESS_TIMEOUT", 5*time.Minute)
	c.ReadinessPoll = env.duration("ORBIT_READINESS_POLL_INTERVAL", 2*time.Second)
	c.StaleAfter = env.duration("ORBIT_STALE_DEPLOYMENT_AFTER", 25*time.Minute)
	c.WorkspaceDir = env.str("ORBIT_BUILD_WORKSPACE_DIR", os.TempDir())
	c.DockerBinary = env.str("ORBIT_DOCKER_BIN", "docker")
	c.GitBinary = env.str("ORBIT_GIT_BIN", "git")
	c.RegistryURL = env.str("ORBIT_REGISTRY_URL", "127.0.0.1:5000")
	c.RegistryInsecure = env.boolean("ORBIT_REGISTRY_INSECURE", !prod)
	c.ImagePrefix = env.str("ORBIT_IMAGE_PREFIX", "127.0.0.1:5000/orbit")

	c.S3Endpoint = os.Getenv("ORBIT_S3_ENDPOINT")
	c.S3Region = env.str("ORBIT_S3_REGION", "us-east-1")
	c.S3Bucket = env.str("ORBIT_S3_BUCKET", "orbit-artifacts")
	c.S3AccessKey = os.Getenv("ORBIT_S3_ACCESS_KEY_ID")
	c.S3SecretKey = os.Getenv("ORBIT_S3_SECRET_ACCESS_KEY")
	c.S3UsePathStyle = env.boolean("ORBIT_S3_USE_PATH_STYLE", true)
	c.S3Prefix = env.str("ORBIT_S3_PREFIX", "orbit")

	c.RateLimitPerMinute = env.integer("ORBIT_RATE_LIMIT_PER_MINUTE", 600)
	c.AuthRateLimitPerMinute = env.integer("ORBIT_AUTH_RATE_LIMIT_PER_MINUTE", 20)
	c.DeploymentRatePerMin = env.integer("ORBIT_DEPLOY_RATE_LIMIT_PER_MINUTE", 30)
	c.RateLimitFailClosed = env.boolean("ORBIT_RATE_LIMIT_FAIL_CLOSED", false)

	if err := env.err(); err != nil {
		return nil, err
	}
	if err := c.loadKeys(); err != nil {
		return nil, err
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) IsProduction() bool { return c.Environment == "production" }

func (c *Config) loadKeys() error {
	prod := c.IsProduction()

	jwtSpec := strings.TrimSpace(os.Getenv("ORBIT_JWT_KEYS"))
	if jwtSpec == "" {
		if prod {
			return errors.New("ORBIT_JWT_KEYS is required in production (format kid:base64secret,...)")
		}
		key := make([]byte, 32)
		copy(key, "orbit-development-only-jwt-key!!")
		c.JWTKeys = map[string][]byte{"dev-1": key}
		c.JWTActiveKID = "dev-1"
		c.Warnings = append(c.Warnings, "using insecure development JWT signing key; set ORBIT_JWT_KEYS outside local development")
	} else {
		keys, err := parseJWTKeys(jwtSpec)
		if err != nil {
			return err
		}
		c.JWTKeys = keys
		c.JWTActiveKID = strings.TrimSpace(os.Getenv("ORBIT_JWT_ACTIVE_KID"))
		if c.JWTActiveKID == "" {
			c.JWTActiveKID = firstKID(jwtSpec)
			c.Warnings = append(c.Warnings, "ORBIT_JWT_ACTIVE_KID not set; using first key in ORBIT_JWT_KEYS")
		}
		if _, ok := keys[c.JWTActiveKID]; !ok {
			return fmt.Errorf("ORBIT_JWT_ACTIVE_KID %q not found in ORBIT_JWT_KEYS", c.JWTActiveKID)
		}
	}

	secretSpec := strings.TrimSpace(os.Getenv("ORBIT_SECRET_KEYS"))
	if secretSpec == "" {
		if prod {
			return errors.New("ORBIT_SECRET_KEYS is required in production (format version:base64key,...)")
		}
		key := make([]byte, 32)
		copy(key, "orbit-development-secret-key-32")
		c.SecretKeys = map[int][]byte{1: key}
		c.SecretActiveKey = 1
		c.Warnings = append(c.Warnings, "using insecure development data-encryption key; set ORBIT_SECRET_KEYS outside local development")
	} else {
		keys, err := security.ParseKeyRing(secretSpec)
		if err != nil {
			return fmt.Errorf("ORBIT_SECRET_KEYS: %w", err)
		}
		rawActive := strings.TrimSpace(os.Getenv("ORBIT_SECRET_ACTIVE_KEY"))
		active := maxVersion(keys)
		if rawActive != "" {
			active, err = strconv.Atoi(rawActive)
			if err != nil {
				return fmt.Errorf("ORBIT_SECRET_ACTIVE_KEY must be an integer: %w", err)
			}
		}
		if _, ok := keys[active]; !ok {
			return fmt.Errorf("active secret key version %d not found in ORBIT_SECRET_KEYS", active)
		}
		c.SecretKeys = keys
		c.SecretActiveKey = active
	}

	if c.AgentToken == "" {
		if prod {
			return errors.New("ORBIT_AGENT_TOKEN is required in production")
		}
		c.AgentToken = "orbit-dev-agent-token"
		c.Warnings = append(c.Warnings, "using development agent token; set ORBIT_AGENT_TOKEN outside local development")
	}
	if prod && c.MetricsToken == "" {
		c.Warnings = append(c.Warnings, "ORBIT_METRICS_TOKEN not set; keep ORBIT_METRICS_ADDR on a private interface")
	}
	return nil
}

func parseJWTKeys(spec string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		kid, b64, ok := strings.Cut(part, ":")
		kid = strings.TrimSpace(kid)
		if !ok || kid == "" {
			return nil, errors.New("ORBIT_JWT_KEYS entries must be kid:base64secret")
		}
		if _, dup := out[kid]; dup {
			return nil, fmt.Errorf("ORBIT_JWT_KEYS has duplicate kid %q", kid)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
		if err != nil {
			return nil, fmt.Errorf("ORBIT_JWT_KEYS key %q is not valid base64", kid)
		}
		if len(raw) < 32 {
			return nil, fmt.Errorf("ORBIT_JWT_KEYS key %q must decode to at least 32 bytes", kid)
		}
		out[kid] = raw
	}
	if len(out) == 0 {
		return nil, errors.New("ORBIT_JWT_KEYS has no keys")
	}
	return out, nil
}

func firstKID(spec string) string {
	first := strings.TrimSpace(strings.Split(spec, ",")[0])
	kid, _, _ := strings.Cut(first, ":")
	return strings.TrimSpace(kid)
}

func maxVersion(keys map[int][]byte) int {
	m := 0
	for v := range keys {
		if v > m {
			m = v
		}
	}
	return m
}

func (c *Config) validate() error {
	switch c.Environment {
	case "development", "test", "staging", "production":
	default:
		return fmt.Errorf("ORBIT_ENV %q must be development, test, staging or production", c.Environment)
	}
	checks := []struct {
		ok  bool
		msg string
	}{
		{c.DatabaseURL != "", "ORBIT_DATABASE_URL is required"},
		{c.WorkerConcurrency >= 1 && c.WorkerConcurrency <= 64, "ORBIT_WORKER_CONCURRENCY must be between 1 and 64"},
		{c.OutboxBatchSize >= 1 && c.OutboxBatchSize <= 1000, "ORBIT_OUTBOX_BATCH_SIZE must be between 1 and 1000"},
		{c.OutboxPollEvery >= 50*time.Millisecond, "ORBIT_OUTBOX_POLL_INTERVAL must be at least 50ms"},
		{c.ReconcilerEvery >= time.Second, "ORBIT_RECONCILER_INTERVAL must be at least 1s"},
		{c.WorkerMaxDeliver >= 1 && c.WorkerMaxDeliver <= 20, "ORBIT_WORKER_MAX_DELIVER must be between 1 and 20"},
		{c.WorkerAckWait >= 5*time.Second && c.WorkerAckWait <= 24*time.Hour, "ORBIT_WORKER_ACK_WAIT must be between 5s and 24h"},
		{c.JWTAccessTTL >= time.Minute && c.JWTAccessTTL <= time.Hour, "ORBIT_JWT_ACCESS_TTL must be between 1m and 1h"},
		{c.RefreshTTL > c.JWTAccessTTL, "ORBIT_REFRESH_TTL must exceed ORBIT_JWT_ACCESS_TTL"},
		{c.FetchTimeout >= 10*time.Second && c.FetchTimeout <= 30*time.Minute, "ORBIT_FETCH_TIMEOUT is out of range"},
		{c.BuildTimeout >= 30*time.Second && c.BuildTimeout <= 2*time.Hour, "ORBIT_BUILD_TIMEOUT is out of range"},
		{c.ReadinessTimeout >= 5*time.Second && c.ReadinessTimeout <= 2*time.Hour, "ORBIT_READINESS_TIMEOUT is out of range"},
		{c.ReadinessPoll >= 100*time.Millisecond, "ORBIT_READINESS_POLL_INTERVAL must be at least 100ms"},
		{c.StaleAfter > c.ReadinessTimeout, "ORBIT_STALE_DEPLOYMENT_AFTER must exceed ORBIT_READINESS_TIMEOUT"},
		{c.RegistryURL != "" && c.ImagePrefix != "", "ORBIT_REGISTRY_URL and ORBIT_IMAGE_PREFIX are required"},
		{!strings.ContainsAny(c.BaseDomain, " /:"), "ORBIT_BASE_DOMAIN must be a bare DNS name"},
		{c.RateLimitPerMinute >= 1 && c.AuthRateLimitPerMinute >= 1 && c.DeploymentRatePerMin >= 1, "rate limit values must be positive"},
		{c.DBMaxConns >= 1 && c.DBMaxConns <= 500, "ORBIT_DB_MAX_CONNS must be between 1 and 500"},
		{c.SecretKeys != nil, "secret key ring not loaded"},
	}
	for _, chk := range checks {
		if !chk.ok {
			return errors.New(chk.msg)
		}
	}
	return nil
}

// envParser reads typed values and records the first parse failure instead of
// silently falling back to defaults.
type envParser struct {
	firstErr error
}

func newEnvParser() *envParser { return &envParser{} }

func (p *envParser) fail(key string, err error) {
	if p.firstErr == nil {
		p.firstErr = fmt.Errorf("%s has an invalid value: %w", key, err)
	}
}

func (p *envParser) str(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func (p *envParser) integer(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		p.fail(key, err)
		return def
	}
	return n
}

func (p *envParser) boolean(key string, def bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		p.fail(key, err)
		return def
	}
	return b
}

func (p *envParser) duration(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		p.fail(key, err)
		return def
	}
	return d
}

func (p *envParser) err() error { return p.firstErr }
