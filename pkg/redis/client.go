// Package redis provides a non-authoritative cache, rate-limiting, and coordination client.
package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

var ErrCacheMiss = errors.New("cache miss")

// Config configures a Redis client connection.
type Config struct {
	Addr        string
	Password    string
	DB          int
	DialTimeout time.Duration
}

// Client wraps go-redis with TICKR caching and rate-limiting helpers.
type Client struct {
	raw *goredis.Client
}

// NewClient connects to Redis and verifies reachability with PING.
func NewClient(ctx context.Context, cfg Config) (*Client, error) {
	if cfg.Addr == "" {
		return nil, fmt.Errorf("redis addr is required")
	}
	dialTimeout := cfg.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 5 * time.Second
	}

	raw := goredis.NewClient(&goredis.Options{
		Addr:        cfg.Addr,
		Password:    cfg.Password,
		DB:          cfg.DB,
		DialTimeout: dialTimeout,
	})

	pingCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	if err := raw.Ping(pingCtx).Err(); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}
	return &Client{raw: raw}, nil
}

// Raw returns the underlying go-redis client for advanced operations (such as pub/sub).
func (c *Client) Raw() *goredis.Client {
	return c.raw
}

// Ping verifies Redis connectivity.
func (c *Client) Ping(ctx context.Context) error {
	if c == nil || c.raw == nil {
		return fmt.Errorf("redis client is nil")
	}
	return c.raw.Ping(ctx).Err()
}

// Close closes the underlying Redis connection pool.
func (c *Client) Close() error {
	if c == nil || c.raw == nil {
		return nil
	}
	return c.raw.Close()
}

// SetJSON serializes val as JSON and stores it with an explicit positive TTL.
func (c *Client) SetJSON(ctx context.Context, key string, val any, ttl time.Duration) error {
	if ttl <= 0 {
		return fmt.Errorf("explicit positive TTL is required for cached key %q", key)
	}
	data, err := json.Marshal(val)
	if err != nil {
		return fmt.Errorf("marshal cache payload: %w", err)
	}
	return c.raw.Set(ctx, key, data, ttl).Err()
}

// GetJSON retrieves and unmarshals JSON into dest, returning ErrCacheMiss when absent.
func (c *Client) GetJSON(ctx context.Context, key string, dest any) error {
	raw, err := c.raw.Get(ctx, key).Bytes()
	if errors.Is(err, goredis.Nil) {
		return ErrCacheMiss
	}
	if err != nil {
		return fmt.Errorf("redis get %q: %w", key, err)
	}
	if err := json.Unmarshal(raw, dest); err != nil {
		return fmt.Errorf("unmarshal cache payload: %w", err)
	}
	return nil
}

// Delete removes one or more keys from Redis.
func (c *Client) Delete(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	return c.raw.Del(ctx, keys...).Err()
}

var rateLimitScript = goredis.NewScript(`
local current = redis.call("INCR", KEYS[1])
if current == 1 then
	redis.call("PEXPIRE", KEYS[1], tonumber(ARGV[1]))
end
return current
`)

// AllowRateLimit increments a fixed-window counter and returns whether the request is within limit.
// The expiration is set atomically only when creating a new window counter so retries do not extend it.
func (c *Client) AllowRateLimit(ctx context.Context, key string, limit int64, window time.Duration) (bool, error) {
	if limit <= 0 || window <= 0 {
		return false, fmt.Errorf("limit and window must be positive")
	}
	ttlMs := window.Milliseconds()
	if ttlMs <= 0 {
		ttlMs = 1
	}
	count, err := rateLimitScript.Run(ctx, c.raw, []string{key}, ttlMs).Int64()
	if err != nil {
		return false, fmt.Errorf("rate limit script: %w", err)
	}
	return count <= limit, nil
}
