package egress

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/cache/memory"
	cacheredis "github.com/baibeicha/flecta/cache/redis"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/web/ratelimit"
	redislimit "github.com/baibeicha/flecta/web/ratelimit/redis"
	goredis "github.com/redis/go-redis/v9"
)

// RateLimiterConfig configures in-memory or Redis-backed rate, concurrency, and quota limiting.
type RateLimiterConfig struct {
	RedisClient   goredis.UniversalClient
	RedisAddr     string
	RedisPassword string
	RedisDB       int
	Cache         cache.Cache
	FailClosed    bool
	Now           func() time.Time
}

type bucketKey struct {
	service string
	rps     float64
	burst   int
}

// MultiLimiter enforces per-(service, subject) token-bucket rate limits,
// concurrency limits, and monthly byte quotas using flecta/web/ratelimit(+redis) and flecta/cache.
type MultiLimiter struct {
	redisClient  goredis.UniversalClient
	ownedRedis   bool
	quotaCache   cache.Cache
	failClosed   bool
	now          func() time.Time
	mu           sync.Mutex
	memLimiters  map[bucketKey]*ratelimit.Limiter
	redLimiters  map[bucketKey]*redislimit.Limiter
	activeConns  map[string]int
}

// NewLimiter constructs a MultiLimiter from cfg.
func NewLimiter(cfg *RateLimiterConfig) (*MultiLimiter, error) {
	if cfg == nil {
		cfg = &RateLimiterConfig{}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	rc := cfg.RedisClient
	owned := false
	if rc == nil && cfg.RedisAddr != "" {
		client, err := redislimit.Connect(context.Background(), &redislimit.Section{
			Addr:     cfg.RedisAddr,
			Password: config.Secret(cfg.RedisPassword),
			DB:       cfg.RedisDB,
		})
		if err != nil {
			return nil, fmt.Errorf("egress: connect redis rate limiter: %w", err)
		}
		rc = client
		owned = true
	}

	qCache := cfg.Cache
	if qCache == nil {
		if rc != nil {
			qCache = cacheredis.New(rc)
		} else {
			qCache = memory.New(nil)
		}
	}

	return &MultiLimiter{
		redisClient: rc,
		ownedRedis:  owned,
		quotaCache:  qCache,
		failClosed:  cfg.FailClosed,
		now:         nowFn,
		memLimiters: make(map[bucketKey]*ratelimit.Limiter),
		redLimiters: make(map[bucketKey]*redislimit.Limiter),
		activeConns: make(map[string]int),
	}, nil
}

// AllowRequest checks monthly byte quota, token-bucket rate limit, and MaxConcurrent.
func (l *MultiLimiter) AllowRequest(ctx context.Context, service, subject string, cfg RateLimitPolicy) (bool, time.Duration, func(), string, error) {
	if l == nil {
		return true, 0, func() {}, "", nil
	}
	key := service + ":" + subject

	// 1. Monthly / window byte quota check.
	if cfg.MonthlyQuotaBytes > 0 && l.quotaCache != nil {
		qKey := l.quotaKey(service, subject)
		if raw, ok, err := l.quotaCache.Get(ctx, qKey); err == nil && ok {
			if used, perr := strconv.ParseInt(string(raw), 10, 64); perr == nil && used >= cfg.MonthlyQuotaBytes {
				return false, time.Hour, func() {}, "monthly byte quota exceeded", nil
			}
		}
	}

	// 2. Token-bucket rate limit check.
	if cfg.RequestsPerSecond > 0 {
		burst := cfg.Burst
		if burst <= 0 {
			burst = int(cfg.RequestsPerSecond)
			if burst < 1 {
				burst = 1
			}
		}
		allowed, retryAfter, err := l.allowToken(ctx, service, key, cfg.RequestsPerSecond, burst)
		if err != nil {
			if l.failClosed {
				return false, time.Second, func() {}, "rate limiter unavailable", err
			}
		} else if !allowed {
			if retryAfter <= 0 {
				retryAfter = time.Second
			}
			return false, retryAfter, func() {}, "rate limit exceeded", nil
		}
	}

	// 3. Concurrency limit check.
	release := func() {}
	if cfg.MaxConcurrent > 0 {
		l.mu.Lock()
		cur := l.activeConns[key]
		if cur >= cfg.MaxConcurrent {
			l.mu.Unlock()
			return false, time.Second, func() {}, "concurrency limit exceeded", nil
		}
		l.activeConns[key] = cur + 1
		l.mu.Unlock()

		var once sync.Once
		release = func() {
			once.Do(func() {
				l.mu.Lock()
				if v := l.activeConns[key]; v <= 1 {
					delete(l.activeConns, key)
				} else {
					l.activeConns[key] = v - 1
				}
				l.mu.Unlock()
			})
		}
	}

	return true, 0, release, "", nil
}

// RecordBytes accumulates transferred bytes against the monthly/window quota.
func (l *MultiLimiter) RecordBytes(ctx context.Context, service, subject string, bytesIn, bytesOut int64, cfg RateLimitPolicy) error {
	if l == nil || cfg.MonthlyQuotaBytes <= 0 || l.quotaCache == nil {
		return nil
	}
	delta := bytesIn + bytesOut
	if delta <= 0 {
		return nil
	}
	qKey := l.quotaKey(service, subject)
	ttl := cfg.Window
	if ttl <= 0 {
		ttl = 32 * 24 * time.Hour
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	var current int64
	if raw, ok, err := l.quotaCache.Get(ctx, qKey); err == nil && ok {
		current, _ = strconv.ParseInt(string(raw), 10, 64)
	}
	return l.quotaCache.Set(ctx, qKey, []byte(strconv.FormatInt(current+delta, 10)), ttl)
}

func (l *MultiLimiter) quotaKey(service, subject string) string {
	now := l.now().UTC()
	return fmt.Sprintf("egress:quota:%04d%02d:%s:%s", now.Year(), now.Month(), service, subject)
}

func (l *MultiLimiter) allowToken(ctx context.Context, service, key string, rps float64, burst int) (bool, time.Duration, error) {
	bk := bucketKey{service: service, rps: rps, burst: burst}
	if l.redisClient != nil {
		l.mu.Lock()
		lim, ok := l.redLimiters[bk]
		if !ok {
			var err error
			lim, err = redislimit.NewWithClock(l.redisClient, &redislimit.Section{
				Prefix:     "trecta:egress:rl:",
				RPS:        rps,
				Burst:      burst,
				KeyBy:      "subject",
				FailClosed: l.failClosed,
			}, l.now)
			if err != nil {
				l.mu.Unlock()
				return false, 0, err
			}
			l.redLimiters[bk] = lim
		}
		l.mu.Unlock()
		return lim.Allow(ctx, key)
	}

	l.mu.Lock()
	lim, ok := l.memLimiters[bk]
	if !ok {
		var err error
		lim, err = ratelimit.NewWithClock(&ratelimit.Section{
			RPS:   rps,
			Burst: burst,
			KeyBy: "subject",
		}, l.now)
		if err != nil {
			l.mu.Unlock()
			return false, 0, err
		}
		l.memLimiters[bk] = lim
	}
	l.mu.Unlock()

	allowed, retry := lim.Allow(key)
	return allowed, retry, nil
}

// Close closes any owned Redis client.
func (l *MultiLimiter) Close() error {
	if l != nil && l.ownedRedis && l.redisClient != nil {
		if c, ok := l.redisClient.(interface{ Close() error }); ok {
			return c.Close()
		}
	}
	return nil
}
