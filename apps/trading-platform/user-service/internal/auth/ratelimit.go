package auth

import (
	"context"
	"sync"
	"time"

	pkgredis "tickr/pkg/redis"
)

// RateLimiter enforces request limits using Redis when available and falls back to
// a bounded fixed-window in-memory limiter if Redis is unavailable or unconfigured.
type RateLimiter struct {
	redisClient *pkgredis.Client
	mu          sync.Mutex
	windows     map[string]windowState
}

type windowState struct {
	count   int64
	resetAt time.Time
}

// NewRateLimiter constructs a RateLimiter backed optionally by Redis.
func NewRateLimiter(rc *pkgredis.Client) *RateLimiter {
	return &RateLimiter{
		redisClient: rc,
		windows:     make(map[string]windowState),
	}
}

// Allow checks whether key may perform another request within window up to limit.
func (r *RateLimiter) Allow(ctx context.Context, key string, limit int64, window time.Duration) bool {
	if limit <= 0 || window <= 0 {
		return true
	}
	if r.redisClient != nil {
		allowed, err := r.redisClient.AllowRateLimit(ctx, key, limit, window)
		if err == nil {
			return allowed
		}
	}

	const maxWindows = 4096

	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.windows) >= maxWindows {
		for k, st := range r.windows {
			if now.After(st.resetAt) {
				delete(r.windows, k)
			}
		}
		// Evict entries with the earliest expiration if active keys still fill the cache.
		if _, exists := r.windows[key]; !exists && len(r.windows) >= maxWindows {
			var oldestKey string
			var oldestReset time.Time
			for k, st := range r.windows {
				if oldestKey == "" || st.resetAt.Before(oldestReset) {
					oldestKey = k
					oldestReset = st.resetAt
				}
			}
			if oldestKey != "" {
				delete(r.windows, oldestKey)
			}
		}
	}

	st, ok := r.windows[key]
	if !ok || now.After(st.resetAt) {
		r.windows[key] = windowState{count: 1, resetAt: now.Add(window)}
		return true
	}
	if st.count >= limit {
		return false
	}
	st.count++
	r.windows[key] = st
	return true
}
