package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/baibeicha/trecta/internal/sub"
	"gopkg.in/yaml.v3"
)

const defaultRemoteFetchTimeout = 30 * time.Second

// IsRemoteURL reports whether path is an HTTP or HTTPS URL.
func IsRemoteURL(path string) bool {
	return sub.IsHTTPURL(path)
}

// ResolveSource resolves explicit (or auto-discovered default local config), and if
// it is an http(s) URL, downloads and caches it locally so flecta/trecta can load
// it and store sidecar overrides safely.
func ResolveSource(ctx context.Context, explicit string) (localPath string, sourceLabel string, hasConfig bool, err error) {
	resolved, ok := ResolvePath(explicit)
	if !ok {
		return "", "", false, nil
	}
	if !IsRemoteURL(resolved) {
		return resolved, resolved, true, nil
	}
	cached, err := MaterializeRemoteConfig(ctx, resolved, nil)
	if err != nil {
		return "", resolved, true, err
	}
	return cached, resolved, true, nil
}

// MaterializeRemoteConfig downloads a YAML or JSON config from rawURL, validates
// that the payload is structured YAML/JSON (not HTML), writes it atomically to a
// deterministic local cache file, and records the source URL in a sibling .source file
// so reloads can re-fetch updates from upstream.
func MaterializeRemoteConfig(ctx context.Context, rawURL string, client *http.Client) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if !IsRemoteURL(trimmed) {
		return "", fmt.Errorf("config: %q is not an http(s) URL", rawURL)
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), defaultRemoteFetchTimeout)
		defer cancel()
	}

	raw, err := sub.FetchURL(ctx, client, trimmed, false)
	if err != nil {
		return "", fmt.Errorf("config: fetch remote %q: %w", trimmed, err)
	}

	ext, err := detectConfigFormatAndValidate(raw, trimmed)
	if err != nil {
		return "", err
	}

	cacheDir := remoteConfigCacheDir()
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", fmt.Errorf("config: create remote cache dir %q: %w", cacheDir, err)
	}

	sum := sha256.Sum256([]byte(trimmed))
	key := hex.EncodeToString(sum[:8])
	localPath := filepath.Join(cacheDir, key+ext)
	sourcePath := remoteSourceSidecarPath(localPath)

	if err := writeFileAtomic(localPath, raw, 0o600); err != nil {
		return "", fmt.Errorf("config: cache remote config %q: %w", localPath, err)
	}
	if err := writeFileAtomic(sourcePath, []byte(trimmed+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("config: save remote source metadata %q: %w", sourcePath, err)
	}
	return localPath, nil
}

// RefreshRemoteConfig re-downloads localPath from its saved remote URL sidecar if
// localPath originated from a remote URL. Returns refreshed=false for local configs.
func RefreshRemoteConfig(ctx context.Context, localPath string) (bool, error) {
	if strings.TrimSpace(localPath) == "" {
		return false, nil
	}
	if IsRemoteURL(localPath) {
		_, err := MaterializeRemoteConfig(ctx, localPath, nil)
		return err == nil, err
	}
	srcURL := RemoteSourceURL(localPath)
	if srcURL == "" {
		return false, nil
	}
	updatedPath, err := MaterializeRemoteConfig(ctx, srcURL, nil)
	if err != nil {
		return false, err
	}
	if updatedPath != localPath {
		if data, rerr := os.ReadFile(updatedPath); rerr == nil {
			_ = writeFileAtomic(localPath, data, 0o600)
		}
	}
	return true, nil
}

// RemoteSourceURL returns the original http(s) URL associated with a cached local
// config path, or "" if localPath is a regular local file.
func RemoteSourceURL(localPath string) string {
	trimmed := strings.TrimSpace(localPath)
	if trimmed == "" || IsRemoteURL(trimmed) {
		return ""
	}
	raw, err := os.ReadFile(remoteSourceSidecarPath(trimmed))
	if err != nil {
		return ""
	}
	u := strings.TrimSpace(string(raw))
	if !IsRemoteURL(u) {
		return ""
	}
	return u
}

func remoteSourceSidecarPath(localPath string) string {
	ext := filepath.Ext(localPath)
	return strings.TrimSuffix(localPath, ext) + ".source"
}

// RemoteConfigCacheDir returns the directory where downloaded remote configs are cached.
func RemoteConfigCacheDir() string {
	return remoteConfigCacheDir()
}

func remoteConfigCacheDir() string {
	if dir := strings.TrimSpace(os.Getenv("TRECTA_CACHE_DIR")); dir != "" {
		return filepath.Join(dir, "remote")
	}
	if userCache, err := os.UserCacheDir(); err == nil && userCache != "" {
		return filepath.Join(userCache, "trecta", "remote")
	}
	return filepath.Join(os.TempDir(), "trecta-remote")
}

func detectConfigFormatAndValidate(raw []byte, rawURL string) (string, error) {
	cleaned := bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	trimmed := bytes.TrimSpace(cleaned)
	if len(trimmed) == 0 {
		return "", fmt.Errorf("config: remote %q returned empty payload", rawURL)
	}
	if trimmed[0] == '<' {
		return "", fmt.Errorf("config: remote %q appears to be HTML/XML rather than YAML or JSON", rawURL)
	}
	if trimmed[0] == '{' {
		var obj map[string]any
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return "", fmt.Errorf("config: parse remote JSON %q: %w", rawURL, err)
		}
		return ".json", nil
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(trimmed, &doc); err != nil {
		return "", fmt.Errorf("config: parse remote YAML %q: %w", rawURL, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return "", fmt.Errorf("config: remote %q must be a YAML or JSON mapping object", rawURL)
	}
	return ".yaml", nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
