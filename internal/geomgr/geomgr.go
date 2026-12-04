// Package geomgr manages GeoIP and GeoSite database caching, downloads,
// validation, status inspection, and diagnostic lookups.
package geomgr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/baibeicha/trectacore"
	"github.com/baibeicha/trectacore/geo"
)

const (
	// DefaultGeoIPURL is the default download source for geoip.dat.
	DefaultGeoIPURL = "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geoip.dat"
	// DefaultGeoSiteURL is the default download source for geosite.dat.
	DefaultGeoSiteURL = "https://github.com/Loyalsoldier/v2ray-rules-dat/releases/latest/download/geosite.dat"

	maxGeoFileBytes    = 64 << 20 // 64 MiB
	defaultHTTPTimeout = 60 * time.Second
	defaultDNSTimeout  = 800 * time.Millisecond
)

var (
	// DefaultTestGeoIPCodes lists common GeoIP country/network codes checked during lookup diagnostics.
	DefaultTestGeoIPCodes = []string{"private", "by", "ru", "cn", "us"}
	// DefaultTestGeoSiteCategories lists common GeoSite categories checked during lookup diagnostics.
	DefaultTestGeoSiteCategories = []string{
		"by", "ru", "youtube", "github", "telegram", "openai",
		"ads", "private", "minecraft", "opencode", "google", "cn",
	}
)

// UpdateOptions configures Update downloads.
type UpdateOptions struct {
	GeoIPURL    string `json:"geoip_url,omitempty"`
	GeoSiteURL  string `json:"geosite_url,omitempty"`
	SkipGeoIP   bool   `json:"skip_geoip,omitempty"`
	SkipGeoSite bool   `json:"skip_geosite,omitempty"`
}

// UpdateResult summarizes completed GeoIP and GeoSite downloads and validation stats.
type UpdateResult struct {
	GeoIPPath    string    `json:"geoip_path,omitempty"`
	GeoSitePath  string    `json:"geosite_path,omitempty"`
	GeoIPURL     string    `json:"geoip_url,omitempty"`
	GeoSiteURL   string    `json:"geosite_url,omitempty"`
	GeoIPBytes   int64     `json:"geoip_bytes,omitempty"`
	GeoSiteBytes int64     `json:"geosite_bytes,omitempty"`
	Stats        geo.Stats `json:"stats"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// StatusResult describes active GeoIP/GeoSite file locations, cache state, and database stats.
type StatusResult struct {
	CacheDir               string     `json:"cache_dir"`
	GeoIPPath              string     `json:"geoip_path,omitempty"`
	GeoIPExists            bool       `json:"geoip_exists"`
	GeoIPSize              int64      `json:"geoip_size,omitempty"`
	GeoIPModTime           time.Time  `json:"geoip_mod_time,omitempty"`
	GeoIPURL               string     `json:"geoip_url"`
	GeoSitePath            string     `json:"geosite_path,omitempty"`
	GeoSiteExists          bool       `json:"geosite_exists"`
	GeoSiteSize            int64      `json:"geosite_size,omitempty"`
	GeoSiteModTime         time.Time  `json:"geosite_mod_time,omitempty"`
	GeoSiteURL             string     `json:"geosite_url"`
	DisableBuiltinFallback bool       `json:"disable_builtin_fallback"`
	ResolveForGeoIP        bool       `json:"resolve_for_geoip"`
	Stats                  *geo.Stats `json:"stats,omitempty"`
	LoadError              string     `json:"load_error,omitempty"`
}

// TestResult reports matched GeoIP codes and GeoSite categories for a target host or IP.
type TestResult struct {
	Target         string    `json:"target"`
	Host           string    `json:"host,omitempty"`
	IP             string    `json:"ip,omitempty"`
	IsIP           bool      `json:"is_ip"`
	ResolvedIPs    []string  `json:"resolved_ips,omitempty"`
	GeoIPMatches   []string  `json:"geoip_matches,omitempty"`
	GeoSiteMatches []string  `json:"geosite_matches,omitempty"`
	Stats          geo.Stats `json:"stats"`
}

// GeoCacheDir returns the directory used to cache downloaded GeoIP/GeoSite databases.
// It checks TRECTA_GEO_DIR first, then os.UserCacheDir()/trecta/geo, and falls back to
// os.TempDir()/trecta-geo.
func GeoCacheDir() string {
	if envDir := strings.TrimSpace(os.Getenv("TRECTA_GEO_DIR")); envDir != "" {
		return filepath.Clean(envDir)
	}
	if userCache, err := os.UserCacheDir(); err == nil && strings.TrimSpace(userCache) != "" {
		return filepath.Join(userCache, "trecta", "geo")
	}
	return filepath.Join(os.TempDir(), "trecta-geo")
}

// ApplyDefaultGeoPaths fills empty GeoIPPath and GeoSitePath on cfg when readable
// cached database files exist in GeoCacheDir().
func ApplyDefaultGeoPaths(cfg *trectacore.Config) {
	if cfg == nil {
		return
	}
	cacheDir := GeoCacheDir()

	if strings.TrimSpace(cfg.Geo.GeoIPPath) == "" {
		for _, name := range []string{"geoip.dat", "Country.mmdb"} {
			candidate := filepath.Join(cacheDir, name)
			if isReadableFile(candidate) {
				cfg.Geo.GeoIPPath = candidate
				break
			}
		}
	}

	if strings.TrimSpace(cfg.Geo.GeoSitePath) == "" {
		candidate := filepath.Join(cacheDir, "geosite.dat")
		if isReadableFile(candidate) {
			cfg.Geo.GeoSitePath = candidate
		}
	}
}

func isReadableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// Update downloads geoip.dat and/or geosite.dat using a direct HTTP transport (Proxy: nil),
// validates the downloaded payloads with geo.Load (DisableBuiltinFallback: true), and
// atomically promotes them to their target destinations.
func Update(ctx context.Context, cfg *trectacore.Config, opts UpdateOptions) (UpdateResult, error) {
	if opts.SkipGeoIP && opts.SkipGeoSite {
		return UpdateResult{}, errors.New("geomgr: both geoip and geosite updates skipped")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	geoIPURL := resolveGeoURL(opts.GeoIPURL, cfgGeoIPURL(cfg), DefaultGeoIPURL)
	geoSiteURL := resolveGeoURL(opts.GeoSiteURL, cfgGeoSiteURL(cfg), DefaultGeoSiteURL)

	if !opts.SkipGeoIP {
		if err := validateHTTPURL(geoIPURL); err != nil {
			return UpdateResult{}, fmt.Errorf("geomgr: invalid geoip url %q: %w", geoIPURL, err)
		}
	}
	if !opts.SkipGeoSite {
		if err := validateHTTPURL(geoSiteURL); err != nil {
			return UpdateResult{}, fmt.Errorf("geomgr: invalid geosite url %q: %w", geoSiteURL, err)
		}
	}

	cacheDir := GeoCacheDir()
	var dstGeoIP, dstGeoSite string
	if !opts.SkipGeoIP {
		dstGeoIP = resolveGeoIPDestPath(cfgGeoIPPath(cfg), cacheDir, geoIPURL)
	}
	if !opts.SkipGeoSite {
		dstGeoSite = resolveDestPath(cfgGeoSitePath(cfg), cacheDir, "geosite.dat")
	}

	tr := newDirectHTTPTransport()
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   defaultHTTPTimeout,
		Transport: tr,
	}

	var tmpGeoIP, tmpGeoSite string
	var geoIPBytes, geoSiteBytes int64
	cleanup := func() {
		if tmpGeoIP != "" {
			_ = os.Remove(tmpGeoIP)
		}
		if tmpGeoSite != "" {
			_ = os.Remove(tmpGeoSite)
		}
	}
	succeeded := false
	defer func() {
		if !succeeded {
			cleanup()
		}
	}()

	if !opts.SkipGeoIP {
		var err error
		tmpGeoIP, geoIPBytes, err = downloadToTemp(ctx, client, geoIPURL, dstGeoIP)
		if err != nil {
			return UpdateResult{}, fmt.Errorf("geomgr: download geoip: %w", err)
		}
	}
	if !opts.SkipGeoSite {
		var err error
		tmpGeoSite, geoSiteBytes, err = downloadToTemp(ctx, client, geoSiteURL, dstGeoSite)
		if err != nil {
			return UpdateResult{}, fmt.Errorf("geomgr: download geosite: %w", err)
		}
	}

	db, err := geo.Load(geo.Options{
		GeoIPPath:              tmpGeoIP,
		GeoSitePath:            tmpGeoSite,
		DisableBuiltinFallback: true,
	})
	if err != nil {
		return UpdateResult{}, fmt.Errorf("geomgr: validate downloaded geo database: %w", err)
	}
	stats := db.Stats()
	if !opts.SkipGeoIP && (stats.GeoIPCodes == 0 || stats.GeoIPPrefixes == 0) {
		return UpdateResult{}, errors.New("geomgr: downloaded geoip database contains no entries")
	}
	if !opts.SkipGeoSite && (stats.GeoSiteCategories == 0 || stats.GeoSiteRules == 0) {
		return UpdateResult{}, errors.New("geomgr: downloaded geosite database contains no entries")
	}

	if tmpGeoIP != "" {
		if err := os.Rename(tmpGeoIP, dstGeoIP); err != nil {
			return UpdateResult{}, fmt.Errorf("geomgr: install geoip %q: %w", dstGeoIP, err)
		}
		tmpGeoIP = ""
	}
	if tmpGeoSite != "" {
		if err := os.Rename(tmpGeoSite, dstGeoSite); err != nil {
			return UpdateResult{}, fmt.Errorf("geomgr: install geosite %q: %w", dstGeoSite, err)
		}
		tmpGeoSite = ""
	}
	succeeded = true

	res := UpdateResult{
		Stats:     stats,
		UpdatedAt: time.Now().UTC(),
	}
	if !opts.SkipGeoIP {
		res.GeoIPPath = dstGeoIP
		res.GeoIPURL = geoIPURL
		res.GeoIPBytes = geoIPBytes
	}
	if !opts.SkipGeoSite {
		res.GeoSitePath = dstGeoSite
		res.GeoSiteURL = geoSiteURL
		res.GeoSiteBytes = geoSiteBytes
	}
	return res, nil
}

// InspectStatus inspects active GeoIP and GeoSite files, cache state, and database stats.
func InspectStatus(cfg *trectacore.Config) StatusResult {
	eff := effectiveGeoConfig(cfg)
	resolveForGeoIP := true
	if eff.ResolveForGeoIP != nil {
		resolveForGeoIP = *eff.ResolveForGeoIP
	}

	res := StatusResult{
		CacheDir:               GeoCacheDir(),
		GeoIPPath:              strings.TrimSpace(eff.GeoIPPath),
		GeoIPURL:               resolveGeoURL("", eff.GeoIPURL, DefaultGeoIPURL),
		GeoSitePath:            strings.TrimSpace(eff.GeoSitePath),
		GeoSiteURL:             resolveGeoURL("", eff.GeoSiteURL, DefaultGeoSiteURL),
		DisableBuiltinFallback: eff.DisableBuiltinFallback,
		ResolveForGeoIP:        resolveForGeoIP,
	}

	if res.GeoIPPath != "" {
		if info, err := os.Stat(res.GeoIPPath); err == nil {
			res.GeoIPExists = true
			if !info.IsDir() {
				res.GeoIPSize = info.Size()
			}
			res.GeoIPModTime = info.ModTime().UTC()
		}
	}
	if res.GeoSitePath != "" {
		if info, err := os.Stat(res.GeoSitePath); err == nil {
			res.GeoSiteExists = true
			if !info.IsDir() {
				res.GeoSiteSize = info.Size()
			}
			res.GeoSiteModTime = info.ModTime().UTC()
		}
	}

	db, err := geo.Load(geo.Options{
		GeoIPPath:              res.GeoIPPath,
		GeoSitePath:            res.GeoSitePath,
		DisableBuiltinFallback: res.DisableBuiltinFallback,
	})
	if err != nil {
		res.LoadError = err.Error()
		return res
	}
	st := db.Stats()
	res.Stats = &st
	return res
}

// TestLookup loads the effective GeoIP/GeoSite databases and tests target (host or IP)
// against common GeoIP codes and GeoSite categories.
func TestLookup(cfg *trectacore.Config, target string) (TestResult, error) {
	return TestLookupContext(context.Background(), cfg, target)
}

// TestLookupContext is like TestLookup with cancellation/deadline control for optional DNS resolution.
func TestLookupContext(ctx context.Context, cfg *trectacore.Config, target string) (TestResult, error) {
	raw := strings.TrimSpace(target)
	if raw == "" {
		return TestResult{}, errors.New("geomgr: empty lookup target")
	}

	host := extractTargetHost(raw)
	if host == "" {
		return TestResult{}, fmt.Errorf("geomgr: invalid lookup target %q", target)
	}

	eff := effectiveGeoConfig(cfg)
	db, err := geo.Load(geo.Options{
		GeoIPPath:              strings.TrimSpace(eff.GeoIPPath),
		GeoSitePath:            strings.TrimSpace(eff.GeoSitePath),
		DisableBuiltinFallback: eff.DisableBuiltinFallback,
	})
	if err != nil {
		return TestResult{}, err
	}

	res := TestResult{
		Target: raw,
		Stats:  db.Stats(),
	}

	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		res.IsIP = true
		res.IP = ip.String()
		for _, code := range DefaultTestGeoIPCodes {
			if db.MatchGeoIP(code, ip) {
				res.GeoIPMatches = append(res.GeoIPMatches, code)
			}
		}
		return res, nil
	}

	res.Host = host
	for _, cat := range DefaultTestGeoSiteCategories {
		if db.MatchGeoSite(cat, host) {
			res.GeoSiteMatches = append(res.GeoSiteMatches, cat)
		}
	}

	resolveForGeoIP := eff.ResolveForGeoIP == nil || *eff.ResolveForGeoIP
	if resolveForGeoIP {
		if ctx == nil {
			ctx = context.Background()
		}
		dnsCtx, cancel := context.WithTimeout(ctx, defaultDNSTimeout)
		defer cancel()
		if addrs, err := net.DefaultResolver.LookupNetIP(dnsCtx, "ip", host); err == nil {
			seenIP := make(map[string]struct{}, len(addrs))
			seenCode := make(map[string]struct{})
			for _, a := range addrs {
				ip := a.Unmap()
				if !ip.IsValid() {
					continue
				}
				ipStr := ip.String()
				if _, ok := seenIP[ipStr]; !ok {
					seenIP[ipStr] = struct{}{}
					res.ResolvedIPs = append(res.ResolvedIPs, ipStr)
				}
				for _, code := range DefaultTestGeoIPCodes {
					if _, matched := seenCode[code]; matched {
						continue
					}
					if db.MatchGeoIP(code, ip) {
						seenCode[code] = struct{}{}
						res.GeoIPMatches = append(res.GeoIPMatches, code)
					}
				}
			}
		}
	}

	return res, nil
}

func effectiveGeoConfig(cfg *trectacore.Config) trectacore.GeoConfig {
	var copyCfg trectacore.Config
	if cfg != nil {
		copyCfg = *cfg
	}
	ApplyDefaultGeoPaths(&copyCfg)
	return copyCfg.Geo
}

func resolveGeoURL(override, fromCfg, fallback string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if s := strings.TrimSpace(fromCfg); s != "" {
		return s
	}
	return fallback
}

func cfgGeoIPURL(cfg *trectacore.Config) string {
	if cfg == nil {
		return ""
	}
	return cfg.Geo.GeoIPURL
}

func cfgGeoSiteURL(cfg *trectacore.Config) string {
	if cfg == nil {
		return ""
	}
	return cfg.Geo.GeoSiteURL
}

func cfgGeoIPPath(cfg *trectacore.Config) string {
	if cfg == nil {
		return ""
	}
	return cfg.Geo.GeoIPPath
}

func cfgGeoSitePath(cfg *trectacore.Config) string {
	if cfg == nil {
		return ""
	}
	return cfg.Geo.GeoSitePath
}

func resolveGeoIPDestPath(explicit, cacheDir, rawURL string) string {
	dst := resolveDestPath(explicit, cacheDir, "geoip.dat")
	mmdbCache := filepath.Clean(filepath.Join(cacheDir, "Country.mmdb"))
	if filepath.Clean(dst) == mmdbCache {
		if u, err := url.Parse(strings.TrimSpace(rawURL)); err != nil || !strings.HasSuffix(strings.ToLower(u.Path), ".mmdb") {
			return filepath.Join(cacheDir, "geoip.dat")
		}
	}
	return dst
}

func resolveDestPath(explicit, cacheDir, defaultName string) string {
	trimmed := strings.TrimSpace(explicit)
	if trimmed == "" {
		return filepath.Join(cacheDir, defaultName)
	}
	if info, err := os.Stat(trimmed); err == nil && info.IsDir() {
		return filepath.Join(trimmed, defaultName)
	}
	return trimmed
}

func validateHTTPURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("unsupported scheme %q (expected http or https)", u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" {
		return errors.New("missing host")
	}
	return nil
}

func newDirectHTTPTransport() *http.Transport {
	return &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
	}
}

func downloadToTemp(ctx context.Context, client *http.Client, rawURL, dstPath string) (string, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("User-Agent", "trecta/1.0")
	req.Header.Set("Accept", "application/octet-stream, */*")

	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		msg := strings.TrimSpace(string(snippet))
		if msg != "" {
			return "", 0, fmt.Errorf("http %d from %q: %s", resp.StatusCode, rawURL, msg)
		}
		return "", 0, fmt.Errorf("http %d from %q", resp.StatusCode, rawURL)
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.Contains(ct, "text/html") {
		return "", 0, fmt.Errorf("unexpected text/html response from %q", rawURL)
	}

	dir := filepath.Dir(dstPath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", 0, fmt.Errorf("create dir %q: %w", dir, err)
		}
	}

	ext := filepath.Ext(dstPath)
	if ext == "" {
		ext = ".dat"
	}
	tmpFile, err := os.CreateTemp(dir, ".trecta-geo-*"+ext)
	if err != nil {
		return "", 0, fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()

	n, copyErr := io.Copy(tmpFile, io.LimitReader(resp.Body, maxGeoFileBytes+1))
	closeErr := tmpFile.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", 0, fmt.Errorf("write temp file: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", 0, fmt.Errorf("close temp file: %w", closeErr)
	}
	if n > maxGeoFileBytes {
		_ = os.Remove(tmpPath)
		return "", 0, fmt.Errorf("response from %q exceeds %d bytes limit", rawURL, maxGeoFileBytes)
	}
	if n == 0 {
		_ = os.Remove(tmpPath)
		return "", 0, fmt.Errorf("empty response from %q", rawURL)
	}
	return tmpPath, n, nil
}

func extractTargetHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil {
			return strings.TrimSuffix(strings.TrimSpace(u.Hostname()), ".")
		}
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return strings.TrimSuffix(strings.Trim(strings.TrimSpace(host), "[]"), ".")
	}
	return strings.TrimSuffix(strings.Trim(s, "[]"), ".")
}
