package egress

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/baibeicha/flecta/config/vault"
)

// SecretProvider fetches key-value secret maps from a secret backend.
type SecretProvider interface {
	GetSecret(ctx context.Context, mount, path string) (map[string]any, error)
}

// VaultClientProvider adapts *vault.Client to SecretProvider.
type VaultClientProvider struct {
	client *vault.Client
}

// NewVaultClientProvider wraps client as a SecretProvider.
func NewVaultClientProvider(client *vault.Client) *VaultClientProvider {
	return &VaultClientProvider{client: client}
}

// GetSecret fetches the secret at path from the configured Vault client.
func (p *VaultClientProvider) GetSecret(ctx context.Context, _, path string) (map[string]any, error) {
	if p == nil || p.client == nil {
		return nil, errors.New("egress: vault client is nil")
	}
	return p.client.Get(ctx, path)
}

// MapSecretProvider is an in-memory SecretProvider useful for testing and static setups.
type MapSecretProvider struct {
	mu      sync.RWMutex
	secrets map[string]map[string]any
}

// NewMapSecretProvider creates an in-memory SecretProvider.
func NewMapSecretProvider(initial map[string]map[string]any) *MapSecretProvider {
	m := &MapSecretProvider{secrets: make(map[string]map[string]any, len(initial))}
	for k, v := range initial {
		cp := make(map[string]any, len(v))
		for fk, fv := range v {
			cp[fk] = fv
		}
		m.secrets[strings.Trim(k, "/")] = cp
	}
	return m
}

// GetSecret returns a secret map by "mount/path" or "path".
func (m *MapSecretProvider) GetSecret(_ context.Context, mount, path string) (map[string]any, error) {
	if m == nil {
		return nil, vault.ErrNotFound
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	p := strings.Trim(path, "/")
	if mount != "" {
		if data, ok := m.secrets[strings.Trim(mount, "/")+"/"+p]; ok {
			return data, nil
		}
	}
	if data, ok := m.secrets[p]; ok {
		return data, nil
	}
	return nil, fmt.Errorf("%w: %s/%s", vault.ErrNotFound, mount, p)
}

type cachedSecret struct {
	value     string
	expiresAt time.Time
}

// SecretResolver resolves vault:// references and literal credentials while
// tracking every plaintext secret so redactors can scrub them from logs, VCR, and events.
type SecretResolver struct {
	provider SecretProvider
	cacheTTL time.Duration
	now      func() time.Time

	mu      sync.RWMutex
	cache   map[string]cachedSecret
	tracked map[string]struct{}
}

// NewSecretResolver creates a SecretResolver backed by vc and/or provider.
func NewSecretResolver(vc *vault.Client, provider SecretProvider, cacheTTL time.Duration) *SecretResolver {
	if provider == nil && vc != nil {
		provider = NewVaultClientProvider(vc)
	}
	if cacheTTL <= 0 {
		cacheTTL = 30 * time.Second
	}
	return &SecretResolver{
		provider: provider,
		cacheTTL: cacheTTL,
		now:      time.Now,
		cache:    make(map[string]cachedSecret),
		tracked:  make(map[string]struct{}),
	}
}

// ParseVaultURI parses "vault://[mount/]path#field" into mount, path, and field.
func ParseVaultURI(raw string) (mount, path, field string, ok bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(trimmed), "vault://") {
		return "", "", "", false, nil
	}
	u, parseErr := url.Parse(trimmed)
	if parseErr != nil {
		return "", "", "", true, fmt.Errorf("egress: invalid vault uri %q: %w", raw, parseErr)
	}
	field = strings.TrimSpace(u.Fragment)
	if field == "" {
		return "", "", "", true, fmt.Errorf("egress: vault uri %q missing #field", raw)
	}
	host := strings.Trim(u.Host, "/")
	p := strings.Trim(u.Path, "/")
	switch {
	case host != "" && p != "":
		mount = host
		path = p
	case host != "":
		path = host
	case p != "":
		if m, rest, cutOK := strings.Cut(p, "/"); cutOK && rest != "" {
			mount = m
			path = rest
		} else {
			path = p
		}
	default:
		return "", "", "", true, fmt.Errorf("egress: vault uri %q missing secret path", raw)
	}
	return mount, path, field, true, nil
}

var embeddedVaultURIRegex = regexp.MustCompile(`(?i)vault://[^\s"']+`)

// ResolveValue resolves one or more vault:// URIs (either the entire string or
// embedded inside a template like "Bearer vault://kv/openai#api_key") or returns
// a literal credential, tracking every resolved plaintext secret for redaction.
func (r *SecretResolver) ResolveValue(ctx context.Context, raw string) (string, error) {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "vault://") {
		return r.resolveSingleVaultURI(ctx, raw)
	}
	matches := embeddedVaultURIRegex.FindAllStringIndex(raw, -1)
	if len(matches) == 0 {
		r.TrackSecret(raw)
		return raw, nil
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		b.WriteString(raw[last:m[0]])
		resolved, err := r.resolveSingleVaultURI(ctx, raw[m[0]:m[1]])
		if err != nil {
			return "", err
		}
		b.WriteString(resolved)
		last = m[1]
	}
	b.WriteString(raw[last:])
	return b.String(), nil
}

func (r *SecretResolver) resolveSingleVaultURI(ctx context.Context, raw string) (string, error) {
	mount, path, field, isVault, err := ParseVaultURI(raw)
	if err != nil {
		return "", err
	}
	if !isVault {
		r.TrackSecret(raw)
		return raw, nil
	}
	if r == nil || r.provider == nil {
		return "", errors.New("egress: vault secret provider is not configured")
	}

	cacheKey := mount + "/" + path + "#" + field
	now := r.now()

	r.mu.RLock()
	if ent, ok := r.cache[cacheKey]; ok && now.Before(ent.expiresAt) {
		r.mu.RUnlock()
		return ent.value, nil
	}
	r.mu.RUnlock()

	data, err := r.provider.GetSecret(ctx, mount, path)
	if err != nil {
		return "", fmt.Errorf("egress: resolve %s: %w", cacheKey, err)
	}
	valAny, exists := data[field]
	if !exists || valAny == nil {
		return "", fmt.Errorf("egress: field %q not found in vault secret %s/%s", field, mount, path)
	}
	val := fmt.Sprint(valAny)
	if val == "" {
		return "", fmt.Errorf("egress: empty field %q in vault secret %s/%s", field, mount, path)
	}

	r.mu.Lock()
	r.cache[cacheKey] = cachedSecret{
		value:     val,
		expiresAt: now.Add(r.cacheTTL),
	}
	r.tracked[val] = struct{}{}
	r.mu.Unlock()

	return val, nil
}

// ResolveMap resolves all values in a header map.
func (r *SecretResolver) ResolveMap(ctx context.Context, m map[string]string) (map[string]string, error) {
	if len(m) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		resolved, err := r.ResolveValue(ctx, v)
		if err != nil {
			return nil, fmt.Errorf("egress: header %q: %w", k, err)
		}
		out[k] = resolved
	}
	return out, nil
}

// TrackSecret records a plaintext secret for redaction.
func (r *SecretResolver) TrackSecret(secret string) {
	if r == nil || secret == "" {
		return
	}
	r.mu.Lock()
	r.tracked[secret] = struct{}{}
	r.mu.Unlock()
}

// TrackedSecrets returns a snapshot of all tracked plaintext secrets.
func (r *SecretResolver) TrackedSecrets() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.tracked) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.tracked))
	for s := range r.tracked {
		out = append(out, s)
	}
	return out
}
