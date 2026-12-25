// Package redis provides the Redis-backed distributed rate limiter and
// best-effort metadata cache. Redis is never the source of truth for
// deployments or secrets; if it is unavailable, correctness is unaffected.
package redis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/orbit-platform/orbit/internal/platform/observability"
)

// Open connects to Redis and verifies connectivity.
func Open(ctx context.Context, url string) (*goredis.Client, error) {
	opts, err := goredis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	client := goredis.NewClient(opts)
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := client.Ping(pingCtx).Err(); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("redis not reachable: %w", err)
	}
	return client, nil
}

// fixedWindowScript atomically increments a bucket and sets its expiry on
// first use. Returns {count, pttl_ms}. A single Lua script makes the counter
// and TTL update atomic across API replicas.
var fixedWindowScript = goredis.NewScript(`
local current = redis.call("INCR", KEYS[1])
if current == 1 then
  redis.call("PEXPIRE", KEYS[1], ARGV[1])
end
local ttl = redis.call("PTTL", KEYS[1])
if ttl < 0 then
  redis.call("PEXPIRE", KEYS[1], ARGV[1])
  ttl = tonumber(ARGV[1])
end
return {current, ttl}
`)

// Decision is the outcome of a rate-limit check.
type Decision struct {
	Allowed    bool
	Limit      int
	Remaining  int
	RetryAfter time.Duration
}

// Limiter is a fixed-window distributed rate limiter backed by Redis.
//
// Failure policy: if Redis errors, Allow returns an error. Callers pass
// failClosed to decide: auth endpoints can choose fail-closed while read-heavy
// endpoints fail open so a Redis outage does not take down the API. Both paths
// increment orbit_rate_limit_backend_errors_total.
type Limiter struct {
	client     *goredis.Client
	logger     *slog.Logger
	metrics    *observability.Metrics
	failClosed bool
	now        func() time.Time
}

// NewLimiter builds a limiter. client may be nil, which makes Allow a no-op
// that allows all traffic (rate limiting disabled).
func NewLimiter(client *goredis.Client, failClosed bool, logger *slog.Logger, metrics *observability.Metrics) *Limiter {
	return &Limiter{client: client, failClosed: failClosed, logger: logger, metrics: metrics, now: time.Now}
}

// Allow checks one request against category+subject. subject is hashed before
// becoming a Redis key so user IDs, IP addresses and org IDs are not stored in
// plaintext in Redis.
func (l *Limiter) Allow(ctx context.Context, category, subject string, limit int, window time.Duration) (Decision, error) {
	if l == nil || l.client == nil || limit <= 0 {
		return Decision{Allowed: true, Limit: limit, Remaining: max(limit-1, 0)}, nil
	}
	sum := sha256.Sum256([]byte(category + "\x00" + subject))
	key := "orbit:rl:" + category + ":" + hex.EncodeToString(sum[:12])
	res, err := fixedWindowScript.Run(ctx, l.client, []string{key}, window.Milliseconds()).Int64Slice()
	if err != nil {
		if l.metrics != nil {
			l.metrics.RateLimitErrors.Inc()
		}
		if l.logger != nil {
			l.logger.WarnContext(ctx, "rate limiter backend error", "category", category, "error", err, "fail_closed", l.failClosed)
		}
		if l.failClosed {
			return Decision{Allowed: false, Limit: limit}, fmt.Errorf("rate limiter unavailable: %w", err)
		}
		return Decision{Allowed: true, Limit: limit, Remaining: limit}, nil
	}
	if len(res) != 2 {
		return Decision{Allowed: true, Limit: limit}, nil
	}
	count, ttlMs := res[0], res[1]
	if count > int64(limit) {
		retry := time.Duration(ttlMs) * time.Millisecond
		if retry < 0 {
			retry = window
		}
		return Decision{Allowed: false, Limit: limit, Remaining: 0, RetryAfter: retry}, nil
	}
	remaining := limit - int(count)
	if remaining < 0 {
		remaining = 0
	}
	return Decision{Allowed: true, Limit: limit, Remaining: remaining}, nil
}

// Cache is a small JSON cache-aside helper. It is best-effort: Redis errors
// are logged at debug level and treated as cache misses. Never use it for
// secrets or deployment status.
type Cache struct {
	client *goredis.Client
	logger *slog.Logger
}

// NewCache returns a cache helper; a nil client disables caching.
func NewCache(client *goredis.Client, logger *slog.Logger) *Cache {
	return &Cache{client: client, logger: logger}
}

// GetJSON loads key into dst. It returns true on a cache hit.
func (c *Cache) GetJSON(ctx context.Context, key string, dst any) bool {
	if c == nil || c.client == nil {
		return false
	}
	raw, err := c.client.Get(ctx, "orbit:cache:"+key).Bytes()
	if err != nil {
		return false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return false
	}
	return true
}

// SetJSON stores v under key with a bounded TTL.
func (c *Cache) SetJSON(ctx context.Context, key string, v any, ttl time.Duration) {
	if c == nil || c.client == nil || ttl <= 0 {
		return
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	if err := c.client.Set(ctx, "orbit:cache:"+key, raw, ttl).Err(); err != nil && c.logger != nil {
		c.logger.DebugContext(ctx, "cache set failed", "key", key, "error", err)
	}
}

// Delete removes keys; failures are ignored because TTLs bound staleness.
func (c *Cache) Delete(ctx context.Context, keys ...string) {
	if c == nil || c.client == nil || len(keys) == 0 {
		return
	}
	prefixed := make([]string, len(keys))
	for i, k := range keys {
		prefixed[i] = "orbit:cache:" + k
	}
	_ = c.client.Del(ctx, prefixed...).Err()
}

// Key builds a namespaced cache key from parts. The first part is the object
// family, remaining parts must not contain ':' (IDs and slugs).
func Key(parts ...string) string { return "orbit:" + strings.Join(parts, ":") }
