package egress

import (
	"context"
	"net/http"
	"time"
)

// RateLimitPolicy configures token-bucket, concurrency, and byte-quota limits
// for an egress service and caller Subject.
type RateLimitPolicy struct {
	RequestsPerSecond float64
	Burst             int
	MaxConcurrent     int
	BandwidthBytesPS  int64
	MonthlyQuotaBytes int64
	Window            time.Duration
}

// Limiter enforces rate, concurrency, and bandwidth/quota limits per service and Subject.
type Limiter interface {
	AllowRequest(ctx context.Context, service, subject string, cfg RateLimitPolicy) (allowed bool, retryAfter time.Duration, release func(), reason string, err error)
	RecordBytes(ctx context.Context, service, subject string, bytesIn, bytesOut int64, cfg RateLimitPolicy) error
}

// CachedResponse holds a serializable HTTP response stored in flecta/cache.
type CachedResponse struct {
	StatusCode int         `json:"status_code"`
	Header     http.Header `json:"header,omitempty"`
	Body       []byte      `json:"body,omitempty"`
	CachedAt   time.Time   `json:"cached_at"`
}

// ResponseCache provides TTL response caching with singleflight stampede protection.
type ResponseCache interface {
	GetOrLoad(ctx context.Context, key string, ttl time.Duration, load func(context.Context) (CachedResponse, error)) (CachedResponse, bool, error)
}

// AuditRecord captures structured egress security metadata without secrets or bodies.
type AuditRecord struct {
	RequestID   string
	Subject     string
	AuthMethod  string
	ClientIP    string
	Service     string
	Method      string
	TargetHost  string
	Path        string
	Outbound    string
	StatusCode  int
	SSRFBlocked bool
	AuthDenied  bool
	RateLimited bool
	CacheHit    bool
	BytesIn     int64
	BytesOut    int64
	Duration    time.Duration
	Error       string
}
