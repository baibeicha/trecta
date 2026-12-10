package egress

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/baibeicha/flecta/cache"
	"github.com/baibeicha/flecta/cache/memory"
)

var _ ResponseCache = (*CacheStore)(nil)

// CacheStore wraps flecta/cache to implement ResponseCache with singleflight
// stampede protection.
type CacheStore struct {
	store  cache.Cache
	prefix string
}

// NewResponseCache creates a CacheStore backed by store (defaulting to an
// in-memory LRU cache when store is nil) and an optional key prefix.
func NewResponseCache(store cache.Cache, prefix string) *CacheStore {
	if store == nil {
		store = memory.New(nil)
	}
	return &CacheStore{
		store:  store,
		prefix: strings.TrimSpace(prefix),
	}
}

// GetOrLoad returns a cached response if present (hit=true), or invokes load
// under flecta/cache singleflight deduplication and caches the result (hit=false).
func (c *CacheStore) GetOrLoad(ctx context.Context, key string, ttl time.Duration, load func(context.Context) (CachedResponse, error)) (CachedResponse, bool, error) {
	if load == nil {
		return CachedResponse{}, false, errors.New("egress: nil cache loader")
	}
	if c == nil || c.store == nil {
		val, err := load(ctx)
		return val, false, err
	}

	fullKey := c.fullKey(key)
	if val, ok, err := cache.GetJSON[CachedResponse](ctx, c.store, fullKey); err == nil && ok {
		return val, true, nil
	}

	val, err := cache.GetOrLoad[CachedResponse](ctx, c.store, fullKey, ttl, load)
	return val, false, err
}

func (c *CacheStore) fullKey(key string) string {
	if c.prefix == "" {
		return key
	}
	return cache.Key(c.prefix, key)
}

// BuildCacheKey builds a deterministic cache key from the request components
// and vary headers using cache.HashKey.
func BuildCacheKey(service, method, path, rawQuery string, varyHeaders http.Header) string {
	ns := strings.TrimSpace(service)
	if ns == "" {
		ns = "egress"
	}

	query := strings.ToUpper(strings.TrimSpace(method)) + " " + path
	if rawQuery != "" {
		query += "?" + rawQuery
	}

	var normalizedHeaders map[string][]string
	if len(varyHeaders) > 0 {
		normalizedHeaders = make(map[string][]string, len(varyHeaders))
		for k, vals := range varyHeaders {
			ck := http.CanonicalHeaderKey(k)
			normalizedHeaders[ck] = append(normalizedHeaders[ck], vals...)
		}
	}

	return cache.HashKey(ns, query, normalizedHeaders)
}
