package egress

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/baibeicha/flecta/audit"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/otel"
	"github.com/baibeicha/flecta/web/metrics"
)

// Auditor records structured egress security audit events using flecta/audit
// after redacting any known secret substrings.
type Auditor struct {
	logger *audit.Logger
}

// NewAuditor creates an Auditor writing to sink (defaulting to audit.NewSlogSink(logger)
// when sink is nil).
func NewAuditor(sink audit.Sink, logger *slog.Logger) *Auditor {
	if sink == nil {
		sink = audit.NewSlogSink(logger)
	}
	return &Auditor{
		logger: audit.New(sink),
	}
}

// LogEgress scrubs sensitive fields in rec with secrets and emits an audit.Event
// without request/response bodies or credentials.
func (a *Auditor) LogEgress(ctx context.Context, rec AuditRecord, secrets ...string) {
	if a == nil || a.logger == nil {
		return
	}

	path := config.RedactSecrets(rec.Path, secrets...)
	errMsg := config.RedactSecrets(rec.Error, secrets...)
	targetHost := config.RedactSecrets(rec.TargetHost, secrets...)
	outbound := config.RedactSecrets(rec.Outbound, secrets...)

	result := auditResult(rec, errMsg)
	meta := map[string]string{
		"service":      rec.Service,
		"method":       rec.Method,
		"target_host":  targetHost,
		"outbound":     outbound,
		"status":       strconv.Itoa(rec.StatusCode),
		"ssrf_blocked": strconv.FormatBool(rec.SSRFBlocked),
		"rate_limited": strconv.FormatBool(rec.RateLimited),
		"cache_hit":    strconv.FormatBool(rec.CacheHit),
		"bytes_in":     strconv.FormatInt(rec.BytesIn, 10),
		"bytes_out":    strconv.FormatInt(rec.BytesOut, 10),
		"duration_ms":  strconv.FormatInt(rec.Duration.Milliseconds(), 10),
	}
	if errMsg != "" {
		meta["error"] = errMsg
	}

	ev := audit.Event{
		Actor:     rec.Subject,
		Action:    "egress.request",
		Resource:  path,
		Result:    result,
		RequestID: rec.RequestID,
		IP:        rec.ClientIP,
		Metadata:  meta,
	}
	_ = a.logger.Log(ctx, ev)
}

func auditResult(rec AuditRecord, errMsg string) string {
	if rec.AuthDenied || rec.SSRFBlocked || rec.RateLimited ||
		rec.StatusCode == http.StatusUnauthorized ||
		rec.StatusCode == http.StatusForbidden {
		return audit.ResultDenied
	}
	if errMsg != "" || rec.StatusCode < 200 || rec.StatusCode >= http.StatusBadRequest {
		return audit.ResultError
	}
	return audit.ResultSuccess
}

// TelemetryConfig configures OpenTelemetry tracing and Prometheus metrics for
// the egress gateway.
type TelemetryConfig struct {
	OTelEndpoint string
	ServiceName  string
	Metrics      *metrics.Registry
	Insecure     bool
	SampleRatio  float64
}

// Telemetry wraps flecta/otel and flecta/web/metrics for egress observability.
type Telemetry struct {
	otel    *otel.Telemetry
	metrics *metrics.Registry
}

// NewTelemetry initializes OpenTelemetry (with auto-instrumentation disabled)
// and bridges the metrics registry into OTel.
func NewTelemetry(cfg TelemetryConfig) (*Telemetry, error) {
	serviceName := strings.TrimSpace(cfg.ServiceName)
	if serviceName == "" {
		serviceName = "trecta-egress"
	}

	tel, err := otel.New(
		context.Background(),
		&otel.Section{
			Endpoint:    cfg.OTelEndpoint,
			Insecure:    cfg.Insecure,
			ServiceName: serviceName,
			SampleRatio: cfg.SampleRatio,
			Metrics:     cfg.OTelEndpoint != "",
		},
		otel.WithAutoInstrument(false),
	)
	if err != nil {
		return nil, err
	}

	reg := cfg.Metrics
	if reg == nil {
		reg = metrics.NewRegistry()
	}
	tel.RegisterMetrics(reg)

	return &Telemetry{
		otel:    tel,
		metrics: reg,
	}, nil
}

// WrapRoundTripper instruments an http.RoundTripper with OpenTelemetry client spans.
func (t *Telemetry) WrapRoundTripper(rt http.RoundTripper) http.RoundTripper {
	if t == nil || t.otel == nil {
		return rt
	}
	return t.otel.WrapRoundTripper(rt)
}

// RecordRequest records egress request, latency, SSRF block, rate-limit, and
// TLS error metrics in the Prometheus registry.
func (t *Telemetry) RecordRequest(_ context.Context, rec AuditRecord) {
	if t == nil || t.metrics == nil {
		return
	}

	status := strconv.Itoa(rec.StatusCode)
	t.metrics.Inc(
		"trecta_egress_requests_total",
		"Total number of egress gateway requests.",
		map[string]string{
			"service":   rec.Service,
			"method":    rec.Method,
			"status":    status,
			"cache_hit": strconv.FormatBool(rec.CacheHit),
		},
	)
	t.metrics.Observe(
		"trecta_egress_request_duration_seconds",
		"Egress gateway request duration in seconds.",
		map[string]string{
			"service": rec.Service,
			"method":  rec.Method,
			"status":  status,
		},
		rec.Duration,
	)

	if rec.SSRFBlocked {
		t.metrics.Inc(
			"trecta_egress_ssrf_blocked_total",
			"Total number of egress requests blocked by SSRF protection.",
			map[string]string{"service": rec.Service},
		)
	}
	if rec.RateLimited {
		t.metrics.Inc(
			"trecta_egress_ratelimited_total",
			"Total number of egress requests rejected by rate limiting.",
			map[string]string{"service": rec.Service},
		)
	}
	if isTLSError(rec.Error) {
		t.metrics.Inc(
			"trecta_egress_tls_errors_total",
			"Total number of egress requests failing with TLS errors.",
			map[string]string{"service": rec.Service},
		)
	}
}

func isTLSError(errMsg string) bool {
	if errMsg == "" {
		return false
	}
	lower := strings.ToLower(errMsg)
	return strings.Contains(lower, "tls") ||
		strings.Contains(lower, "x509") ||
		strings.Contains(lower, "certificate")
}

// Metrics returns the underlying flecta/web/metrics registry.
func (t *Telemetry) Metrics() *metrics.Registry {
	if t == nil {
		return nil
	}
	return t.metrics
}

// Shutdown flushes and shuts down the underlying OpenTelemetry providers.
func (t *Telemetry) Shutdown(ctx context.Context) error {
	if t == nil || t.otel == nil {
		return nil
	}
	return t.otel.Shutdown(ctx)
}
